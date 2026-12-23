package memory

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- push devices -------------------------------------------------------- //

// The model retries' class machinery (modelrecords.go), keyed by the device's
// id. A record is kept as a read answers it, its instants already resolved.

func newPushDevices() entryRecords[coord.PushDevice, coord.PushDevice] {
	return entryRecords[coord.PushDevice, coord.PushDevice]{
		stamp: func(v coord.PushDevice, version uint64) coord.PushDevice {
			v.Version, v.Groups = version, slices.Clone(v.Groups)
			return v
		},
		update: func(v *coord.PushDevice, _ string, _ bool) coord.PushDevice {
			if v == nil {
				return coord.PushDevice{}
			}
			return *v
		},
	}
}

// PushDevice reads one device.
func (f *Fleet) PushDevice(_ context.Context, id string) (coord.PushDevice, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.pushDevices.records[id]
	return d, ok, nil
}

// ListPushDevices returns every device, ordered by id.
func (f *Fleet) ListPushDevices(context.Context) ([]coord.PushDevice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pushDevices.sortedLocked(), nil
}

// AddPushDevice writes d where its id holds no record.
func (f *Fleet) AddPushDevice(_ context.Context, d coord.PushDevice) (bool, error) {
	if err := d.ValidateAdded(); err != nil {
		return false, err
	}
	if err := holdRecord(coord.PushDeviceKey(d.ID), d, coord.SmallValueBytes); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, held := f.pushDevices.records[d.ID]; held {
		return false, nil
	}
	f.pushDevices.storeLocked(f, d.ID, d.Read(stamp[coord.InPositions](f)))
	return true, nil
}

// UpdatePushDevice writes d at d.Version; a moved or removed record is a lost
// race.
func (f *Fleet) UpdatePushDevice(_ context.Context, d coord.PushDevice) (bool, error) {
	if err := d.Validate(); err != nil {
		return false, err
	}
	if err := holdRecord(coord.PushDeviceKey(d.ID), d, coord.SmallValueBytes); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.pushDevices.records[d.ID]
	if !ok || d.Version == 0 || held.Version != d.Version {
		return false, nil
	}
	f.pushDevices.storeLocked(f, d.ID, d.Read(stamp[coord.InPositions](f)))
	return true, nil
}

// DeletePushDevice removes d where it still holds at d.Version.
func (f *Fleet) DeletePushDevice(_ context.Context, d coord.PushDevice) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.pushDevices.records[d.ID]
	if !ok || d.Version == 0 || held.Version != d.Version {
		return false, nil
	}
	f.pushDevices.removeLocked(d.ID)
	return true, nil
}
