package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- push devices -------------------------------------------------------- //

// One record per browser a person is told on, filed in the positions register
// under a class of its own: see internal/coord's pushdevice.go. The model
// retries' verbs (modelrecords.go), over the device's id.

var pushDeviceClass = entryClass[coord.PushDevice]{
	name:   "the push devices",
	filter: coord.DocumentFilter(coord.PushDeviceClass),
	key:    coord.PushDeviceKey,
	entry:  coord.PushDeviceEntryOf,
	stored: func(d coord.PushDevice, id string, version uint64) coord.PushDevice {
		// A RECORD DESCRIBES THE DEVICE IT IS FILED UNDER, whatever its body says.
		d.ID, d.Version = id, version
		return d
	},
	took: coord.PushDevice.Read,
}

// PushDevice reads one device.
func (f *FleetStore) PushDevice(ctx context.Context, id string) (coord.PushDevice, bool, error) {
	return pushDeviceClass.read(ctx, f, id)
}

// ListPushDevices returns every device, ordered by id.
func (f *FleetStore) ListPushDevices(ctx context.Context) ([]coord.PushDevice, error) {
	return pushDeviceClass.list(ctx, f)
}

// AddPushDevice writes d where its id holds no record.
func (f *FleetStore) AddPushDevice(ctx context.Context, d coord.PushDevice) (bool, error) {
	if err := d.ValidateAdded(); err != nil {
		return false, err
	}
	_, added, err := pushDeviceClass.create(ctx, f, d.ID, d)
	return added, err
}

// UpdatePushDevice writes d at d.Version; a moved or removed record is a lost
// race.
func (f *FleetStore) UpdatePushDevice(ctx context.Context, d coord.PushDevice) (bool, error) {
	if err := d.Validate(); err != nil {
		return false, err
	}
	_, updated, err := pushDeviceClass.update(ctx, f, d.ID, d, d.Version)
	return updated, err
}

// DeletePushDevice removes d where it still holds at d.Version.
func (f *FleetStore) DeletePushDevice(ctx context.Context, d coord.PushDevice) (bool, error) {
	return pushDeviceClass.remove(ctx, f, d.ID, d.Version)
}
