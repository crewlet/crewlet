package memory

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// PutPositions writes a node's row. See the KV backend for why it is a plain
// write rather than a compare-and-set.
//
// THE ROW IS STORED AT THE TWIN'S OWN INSTANT ([coord.NodePositions.StoredAt]),
// read from its clock under the lock that stores it, as the broker stamps an
// entry with its leader's — and whatever instant the caller put there is
// dropped, since the KV backend never writes the field either.
func (f *Fleet) PutPositions(_ context.Context, p coord.NodePositions) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.PositionKey(p.NodeID), p, coord.SmallValueBytes); err != nil {
		return err
	}
	if p.At.IsZero() {
		p.At = time.Now().UTC()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.positions == nil {
		f.positions = map[string]coord.NodePositions{}
	}
	// CLONED ON THE WAY IN. The caller keeps its map and would otherwise be
	// writing into the store's copy afterwards — a shared map is the one
	// aliasing bug a twin can have that the real backend cannot, because
	// the real one serialises.
	row := p
	row.Domains = maps.Clone(p.Domains)
	row.StoredAt = stamp[coord.InPositions](f)
	f.positions[p.NodeID] = row
	return nil
}

// Positions reads every node's row, each with the instant it was stored, in
// node order so two captures of one estate are diffable.
func (f *Fleet) Positions(_ context.Context) ([]coord.NodePositions, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.NodePositions, 0, len(f.positions))
	for _, id := range slices.Sorted(maps.Keys(f.positions)) {
		row := f.positions[id]
		row.Domains = maps.Clone(row.Domains)
		out = append(out, row)
	}
	return out, nil
}

// ReadablePositions is [Fleet.Positions]: nothing here has to decode.
func (f *Fleet) ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error) {
	rows, err := f.Positions(ctx)
	return rows, nil, err
}

// PositionsOf reads one node's row.
func (f *Fleet) PositionsOf(_ context.Context, nodeID string) (coord.NodePositions, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.positions[nodeID]
	row.Domains = maps.Clone(row.Domains)
	return row, ok, nil
}

// PutHold writes or renews a trim hold. See the KV backend for why it lives
// in the same register as a node's positions.
func (f *Fleet) PutHold(_ context.Context, h coord.TrimHold) error {
	if err := h.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.HoldKey(h.Owner), h, coord.SmallValueBytes); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.holds == nil {
		f.holds = map[string]coord.TrimHold{}
	}
	// CLONED ON THE WAY IN, for the reason the positions row is: a shared
	// map is the one aliasing bug a twin can have and the real backend
	// cannot, because the real one serialises.
	hold := h
	hold.Streams = maps.Clone(h.Streams)
	// THE STORE'S REVISION, never the caller's, which the KV never stores.
	f.version++
	hold.Revision = f.version
	f.holds[h.Owner] = hold
	return nil
}

// Holds reads every live pin, in owner order so two captures are diffable.
func (f *Fleet) Holds(_ context.Context) ([]coord.TrimHold, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.TrimHold, 0, len(f.holds))
	for _, owner := range slices.Sorted(maps.Keys(f.holds)) {
		hold := f.holds[owner]
		hold.Streams = maps.Clone(hold.Streams)
		out = append(out, hold)
	}
	return out, nil
}

// ReleaseHold removes one.
func (f *Fleet) ReleaseHold(_ context.Context, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.holds, owner)
	return nil
}

// PutFloor writes one domain's published trim floor. See the KV backend for
// why it lives in the same register as the positions and the holds.
func (f *Fleet) PutFloor(_ context.Context, floor coord.TrimFloor) error {
	if err := floor.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.FloorKey(floor.Domain), floor, coord.SmallValueBytes); err != nil {
		return err
	}
	if floor.At.IsZero() {
		floor.At = time.Now().UTC()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.floors == nil {
		f.floors = map[string]coord.TrimFloor{}
	}
	// CLONED ON THE WAY IN, for the reason the other two rows are: the
	// terms are a slice the caller keeps, and a shared one is the aliasing
	// bug only a twin can have.
	row := floor
	row.Terms = slices.Clone(floor.Terms)
	f.floors[floor.Domain] = row
	return nil
}

// Floor reads one domain's row, cloned on the way out for the reason every
// row here is cloned on the way in.
func (f *Fleet) Floor(_ context.Context, domain string) (coord.TrimFloor, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.floors[domain]
	if !ok {
		return coord.TrimFloor{}, false, nil
	}
	row.Terms = slices.Clone(row.Terms)
	return row, true, nil
}

// PutBackupPoint writes one node's newest backup, or the operator's newest
// acknowledgement of one log, at the point's own key. See the KV backend for
// why it lives in the same register as the positions, the holds and the
// floors, and [coord.BackupPointKey] for why an acknowledgement is keyed by its
// log.
func (f *Fleet) PutBackupPoint(_ context.Context, p coord.BackupPoint) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.BackupPointKey(p), p, coord.SmallValueBytes); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.backups == nil {
		f.backups = map[string]coord.BackupPoint{}
	}
	// CLONED ON THE WAY IN, for the reason every row here is.
	row := p
	row.Streams = maps.Clone(p.Streams)
	f.backups[coord.BackupPointKey(p)] = row
	return nil
}

// BackupPoints reads every row, in key order so two captures are diffable.
func (f *Fleet) BackupPoints(_ context.Context) ([]coord.BackupPoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.BackupPoint, 0, len(f.backups))
	for _, key := range slices.Sorted(maps.Keys(f.backups)) {
		row := f.backups[key]
		row.Streams = maps.Clone(row.Streams)
		out = append(out, row)
	}
	return out, nil
}

// ForgetBackupPoint removes every row one owner holds — the operator's
// acknowledgement of every log, under [coord.OperatorBackupOwner].
func (f *Fleet) ForgetBackupPoint(_ context.Context, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	maps.DeleteFunc(f.backups, func(_ string, row coord.BackupPoint) bool {
		return row.Owner == owner
	})
	return nil
}

// OpenMaintenance takes the exclusion, first-writer-wins. See the KV backend
// for why the create is the whole of it.
func (f *Fleet) OpenMaintenance(_ context.Context, op coord.MaintenanceOperation) (
	coord.MaintenanceOperation, bool, error) {

	if err := op.Validate(); err != nil {
		return coord.MaintenanceOperation{}, false, err
	}
	if err := holdRecord(coord.MaintenanceKey(op.Stream), op, coord.SmallValueBytes); err != nil {
		return coord.MaintenanceOperation{}, false, err
	}
	if op.EnteredAt.IsZero() {
		op.EnteredAt = time.Now().UTC()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.maintenance == nil {
		f.maintenance = map[string]coord.MaintenanceOperation{}
	}
	if held, taken := f.maintenance[op.Stream]; taken {
		return cloneOperation(held), false, nil
	}
	f.maintRev++
	op.Revision = f.maintRev
	f.maintenance[op.Stream] = cloneOperation(op)
	return cloneOperation(op), true, nil
}

// Maintenance reads one stream's operation.
func (f *Fleet) Maintenance(_ context.Context, stream string) (
	coord.MaintenanceOperation, bool, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	op, found := f.maintenance[stream]
	if !found {
		return coord.MaintenanceOperation{}, false, nil
	}
	return cloneOperation(op), true, nil
}

// UpdateMaintenance writes it back, conditional on the revision.
func (f *Fleet) UpdateMaintenance(_ context.Context, op coord.MaintenanceOperation) error {
	if err := op.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.MaintenanceKey(op.Stream), op, coord.SmallValueBytes); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held, found := f.maintenance[op.Stream]
	if !found || held.Revision != op.Revision {
		return coord.ErrMaintenanceMoved
	}
	f.maintRev++
	op.Revision = f.maintRev
	f.maintenance[op.Stream] = cloneOperation(op)
	return nil
}

// CloseMaintenance releases the exclusion, conditional on the same revision.
func (f *Fleet) CloseMaintenance(_ context.Context, stream, _ string, revision uint64) error {
	if revision == 0 {
		return fmt.Errorf("coord: closing the maintenance window on %s needs the "+
			"revision it was read at", stream)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held, found := f.maintenance[stream]
	if !found {
		return nil
	}
	if held.Revision != revision {
		return coord.ErrMaintenanceMoved
	}
	delete(f.maintenance, stream)
	return nil
}

// PutAdmission records that a node is about to publish.
func (f *Fleet) PutAdmission(_ context.Context, a coord.Admission) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.AdmissionKey(a.NodeID), a, coord.SmallValueBytes); err != nil {
		return err
	}
	if a.At.IsZero() {
		a.At = time.Now().UTC()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.admissions == nil {
		f.admissions = map[string]coord.Admission{}
	}
	f.admissions[a.NodeID] = a
	return nil
}

// Admissions reads every node's, in node order so two captures are diffable.
func (f *Fleet) Admissions(_ context.Context) ([]coord.Admission, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.Admission, 0, len(f.admissions))
	for _, node := range slices.Sorted(maps.Keys(f.admissions)) {
		out = append(out, f.admissions[node])
	}
	return out, nil
}

// ForgetAdmission withdraws one, conditional on the incarnation holding it.
func (f *Fleet) ForgetAdmission(_ context.Context, nodeID, incarnation string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, found := f.admissions[nodeID]; found && held.Incarnation == incarnation {
		delete(f.admissions, nodeID)
	}
	return nil
}

// PutMaintenanceAck records one participant's restart for one log's window,
// at the key the KV backend writes it under ([coord.MaintenanceAckKey]).
func (f *Fleet) PutMaintenanceAck(_ context.Context, ack coord.MaintenanceAck) error {
	if err := ack.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.MaintenanceAckKey(ack.Stream, ack.NodeID), ack, coord.SmallValueBytes); err != nil {
		return err
	}
	if ack.At.IsZero() {
		ack.At = time.Now().UTC()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.maintAcks == nil {
		f.maintAcks = map[string]coord.MaintenanceAck{}
	}
	f.maintAcks[coord.MaintenanceAckKey(ack.Stream, ack.NodeID)] = ack
	return nil
}

// MaintenanceAcks reads every participant's for one log's window, in node
// order.
func (f *Fleet) MaintenanceAcks(_ context.Context, stream string) (
	[]coord.MaintenanceAck, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	var out []coord.MaintenanceAck
	for _, ack := range f.maintAcks {
		if ack.Stream == stream {
			out = append(out, ack)
		}
	}
	slices.SortFunc(out, func(a, b coord.MaintenanceAck) int {
		return strings.Compare(a.NodeID, b.NodeID)
	})
	return out, nil
}

// cloneOperation deep-copies the reference types a caller keeps, for the
// reason every other row here is cloned: a shared map or slice is the one
// aliasing bug a twin can have and the real backend cannot.
func cloneOperation(op coord.MaintenanceOperation) coord.MaintenanceOperation {
	out := op
	out.Participants = slices.Clone(op.Participants)
	out.Excluded = slices.Clone(op.Excluded)
	out.ExcludedBy = maps.Clone(op.ExcludedBy)
	out.Journal = slices.Clone(op.Journal)
	out.WriteIncarnations = maps.Clone(op.WriteIncarnations)
	// NEVER STORED, as the KV backend's JSON leaves them out: a reader judges
	// them afresh.
	out.Retired, out.RetiredUnjudged = nil, false
	return out
}

// RetireNode writes a node's retirement. See the KV backend.
func (f *Fleet) RetireNode(_ context.Context, r coord.NodeRetirement) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.RetirementKey(r.NodeID), r, coord.SmallValueBytes); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.retirements == nil {
		f.retirements = map[string]coord.NodeRetirement{}
	}
	r.StoredAt = stamp[coord.InPositions](f)
	f.retirements[r.NodeID] = r
	return nil
}

// NodeRetirements reads every retirement, by node.
func (f *Fleet) NodeRetirements(_ context.Context) ([]coord.NodeRetirement, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.NodeRetirement, 0, len(f.retirements))
	for _, id := range slices.Sorted(maps.Keys(f.retirements)) {
		out = append(out, f.retirements[id])
	}
	return out, nil
}

// PutCaptureStamp writes a node's capture stamp record, stored at the twin's
// own instant. See the KV backend.
func (f *Fleet) PutCaptureStamp(_ context.Context, r coord.CaptureStampRecord) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.CaptureStampKey(r.NodeID), r, coord.SmallValueBytes); err != nil {
		return err
	}
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stamps == nil {
		f.stamps = map[string]coord.CaptureStampRecord{}
	}
	r.StoredAt = stamp[coord.InPositions](f)
	f.stamps[r.NodeID] = r
	return nil
}

// PutRecordReads writes a node's record of which fields it reads on a log. See
// the KV backend.
func (f *Fleet) PutRecordReads(_ context.Context, r coord.RecordReads) error {
	if err := r.Validate(); err != nil {
		return err
	}
	key := coord.RecordReadsKey(r.Log, r.NodeID)
	if err := holdRecord(key, r, coord.SmallValueBytes); err != nil {
		return err
	}
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	r.Fields = slices.Clone(r.Fields)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordReads == nil {
		f.recordReads = map[string]coord.RecordReads{}
	}
	f.recordReads[key] = r
	return nil
}

// RecordReadsOf reads one node's record for one log.
func (f *Fleet) RecordReadsOf(_ context.Context, log, nodeID string) (coord.RecordReads, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.recordReads[coord.RecordReadsKey(log, nodeID)]
	r.Fields = slices.Clone(r.Fields)
	return r, ok, nil
}

// PutClock writes a node's clock row, stored at the twin's own instant. See
// the KV backend.
func (f *Fleet) PutClock(_ context.Context, c coord.NodeClock) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.ClockKey(c.NodeID), c, coord.SmallValueBytes); err != nil {
		return err
	}
	if c.At.IsZero() {
		c.At = time.Now().UTC()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.clocks == nil {
		f.clocks = map[string]coord.NodeClock{}
	}
	c.StoredAt = stamp[coord.InPositions](f)
	f.clocks[c.NodeID] = c
	return nil
}

// Clocks reads every node's clock row, by node.
func (f *Fleet) Clocks(_ context.Context) ([]coord.NodeClock, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.NodeClock, 0, len(f.clocks))
	for _, id := range slices.Sorted(maps.Keys(f.clocks)) {
		out = append(out, f.clocks[id])
	}
	return out, nil
}

// NodeRecords reads every node's position row, clock row, capture stamp record and
// retirement. See the KV backend.
func (f *Fleet) NodeRecords(ctx context.Context) (out coord.NodeRecords, err error) {
	if out.Positions, err = f.Positions(ctx); err != nil {
		return out, err
	}
	if out.Clocks, err = f.Clocks(ctx); err != nil {
		return out, err
	}
	if out.Retirements, err = f.NodeRetirements(ctx); err != nil {
		return out, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(f.stamps)) {
		out.CaptureStamps = append(out.CaptureStamps, f.stamps[id])
	}
	return out, nil
}
