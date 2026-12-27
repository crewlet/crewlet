package memory

import (
	"bytes"
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the seat access ledger -------------------------------------------- //

// SeatAccessRecords returns every record for one integration, by handle.
func (f *Fleet) SeatAccessRecords(_ context.Context, kind string) (map[string][]byte, error) {
	if kind == "" {
		return nil, errors.New("coord/memory: the seat access ledger is read per integration")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]byte{}
	for handle, value := range f.seatAccess[kind] {
		// CLONED on the way out, as on the way in, as the KV backend's
		// copy makes it.
		out[handle] = bytes.Clone(value)
	}
	return out, nil
}

// AllSeatAccessRecords returns every record of every integration, by
// integration then handle.
func (f *Fleet) AllSeatAccessRecords(_ context.Context) (map[string]map[string][]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]map[string][]byte{}
	for kind, records := range f.seatAccess {
		if len(records) == 0 {
			continue
		}
		out[kind] = map[string][]byte{}
		for handle, value := range records {
			out[kind][handle] = bytes.Clone(value)
		}
	}
	return out, nil
}

// SeatAccessRecord is one seat's record at one integration, false where none.
func (f *Fleet) SeatAccessRecord(_ context.Context, kind, handle string) ([]byte, bool, error) {
	if kind == "" || handle == "" {
		return nil, false, errors.New("coord/memory: a seat access record is read per integration and seat")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	value, found := f.seatAccess[kind][handle]
	if !found {
		return nil, false, nil
	}
	return bytes.Clone(value), true, nil
}

// PutSeatAccessRecord records one seat's record at one integration.
func (f *Fleet) PutSeatAccessRecord(_ context.Context, kind, handle string, value []byte) error {
	if kind == "" || handle == "" {
		return errors.New("coord/memory: a seat access record needs its integration and its seat")
	}
	if err := coord.HoldValue("the "+kind+" access record of "+handle, len(value), coord.MaxSeatAccessBytes); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seatAccess[kind] == nil {
		f.seatAccess[kind] = map[string][]byte{}
	}
	f.seatAccess[kind][handle] = bytes.Clone(value)
	f.tellSeatAccessLocked(kind, handle)
	return nil
}

// DeleteSeatAccessRecord drops one seat's record; deleting one that is not
// there is the outcome asked for.
func (f *Fleet) DeleteSeatAccessRecord(_ context.Context, kind, handle string) error {
	if kind == "" || handle == "" {
		return errors.New("coord/memory: a seat access record needs its integration and its seat")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, there := f.seatAccess[kind][handle]; !there {
		return nil
	}
	delete(f.seatAccess[kind], handle)
	f.tellSeatAccessLocked(kind, handle)
	return nil
}

// WatchSeatAccess streams every record, the marker, then every change.
func (f *Fleet) WatchSeatAccess(ctx context.Context) (<-chan coord.SeatAccessUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var there []coord.SeatAccessUpdate
	for kind, records := range f.seatAccess {
		for handle, value := range records {
			there = append(there, coord.SeatAccessUpdate{Kind: kind, Handle: handle, Value: bytes.Clone(value)})
		}
	}
	w := newWatcher(append(there, coord.SeatAccessUpdate{Current: true})...)
	if f.seatAccessWatchers == nil {
		f.seatAccessWatchers = map[*watcher[coord.SeatAccessUpdate]]struct{}{}
	}
	f.seatAccessWatchers[w] = struct{}{}
	return w.serve(ctx, func() {
		f.mu.Lock()
		delete(f.seatAccessWatchers, w)
		f.mu.Unlock()
	}), nil
}

// tellSeatAccessLocked tells every watch what one record is now, a copy each.
func (f *Fleet) tellSeatAccessLocked(kind, handle string) {
	for w := range f.seatAccessWatchers {
		w.push(coord.SeatAccessUpdate{Kind: kind, Handle: handle, Value: bytes.Clone(f.seatAccess[kind][handle])})
	}
}
