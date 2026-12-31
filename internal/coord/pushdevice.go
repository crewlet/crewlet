package coord

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sync"

	"github.com/google/uuid"
)

// THE BROWSERS PEOPLE ARE TOLD ON: one record per browser a person turned
// notifications on in, so any node can tell them what waits. ONE BROWSER, ONE
// RECORD, whoever uses it: the entry is a digest of the address its push
// service gave it, so the next person to turn them on there takes the record
// over, and nobody's are shown to whoever signed in after them. The address and
// its keys are sealed under the fleet keyring (internal/pushdevice), because the
// three together identify a person's device. No age: what ends one is a decision
// against the identity estate. It lives in the positions register.

// PushDevice is one browser a person is told on.
type PushDevice struct {
	// ID is a digest of the browser's address at its push service, and the
	// record's entry.
	ID string `json:"id"`
	// Person is whose device it is.
	Person string `json:"person"`
	// Session is the session its browser last confirmed it from.
	Session PushSession `json:"session"`
	// Key is the company's public key its browser takes messages under.
	Key string `json:"key"`
	// Sealed is its address, keys and name, sealed under the fleet keyring;
	// empty on a removed device.
	Sealed string `json:"sealed,omitempty"`
	// Groups are what it is told, by name (personpush.Group); none on a
	// removed device.
	Groups []string `json:"groups,omitempty"`
	// Removed marks a device its person removed from another one. The record
	// stays because the browser still holds its address and confirms it at its
	// next visit, which must not add it again.
	Removed bool `json:"removed,omitempty"`
	// AddedAt is when its person turned it on, and SeenAt when its browser last
	// confirmed it, or when its person removed it: each written zero by the
	// revision that says so and read as its stamp, and carried forward by every
	// write after (ADR-0210).
	AddedAt Stored[InPositions] `json:"added_at,omitzero"`
	SeenAt  Stored[InPositions] `json:"seen_at,omitzero"`
	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// PushSession is what a session's bearer states of it, kept with the device
// confirmed from it: whatever ends that session before its time ends the device
// too, and only these say so once the browser is closed.
type PushSession struct {
	// Lineage names the session.
	Lineage string `json:"lineage"`
	// Epoch is the person's revocation counter it was opened at.
	Epoch uint64 `json:"epoch"`
	// Generation is the company's, as the node that confirmed the device has it
	// and never as the bearer states it: nobody can forge one that no end reaches.
	Generation uint64 `json:"generation"`
	// Start is where the identity log recorded its start, packed.
	Start uint64 `json:"start"`
	// KeyTag names the fleet's key that its bearer was signed under
	// (runtoken.KeyTag). THE DEVICE ENDS WITH THAT KEY, whatever else this says:
	// whoever has the key can have written all of it.
	KeyTag string `json:"key_tag"`
}

const (
	// MaxPushDeviceSealedBytes is the most a device's sealed half may hold: the
	// widest one a browser can state fits it
	// (pushdevice.TestTheWidestDeviceFitsItsRecord).
	MaxPushDeviceSealedBytes = 8 << 10

	// MaxPushDeviceGroups is the most groups a device is told of.
	MaxPushDeviceGroups = 16

	// MaxPushDeviceGroupBytes is the longest group's name.
	MaxPushDeviceGroupBytes = 32

	// MaxPushKeyTagBytes is the longest tag of a key.
	MaxPushKeyTagBytes = 32
)

// The shapes a record's names are held to, compiled at first use for the
// insight records' reason.
var (
	pushDeviceIDShape    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{64}$`) })
	pushDeviceKeyShape   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_-]{87}$`) })
	pushDeviceGroupShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(fmt.Sprintf(`^[a-z][a-z_]{0,%d}$`, MaxPushDeviceGroupBytes-1))
	})
)

// Validate refuses a record that is not the shape this file promises.
func (d PushDevice) Validate() error {
	switch {
	case !pushDeviceIDShape().MatchString(d.ID):
		return fmt.Errorf("coord: a push device's id must be a SHA-256 digest in lower-case hex")
	case uuid.Validate(d.Person) != nil:
		return fmt.Errorf("coord: a push device must name its person by id")
	case uuid.Validate(d.Session.Lineage) != nil:
		return fmt.Errorf("coord: a push device must name the session it was confirmed from")
	case d.Session.KeyTag == "" || !plainWithin(d.Session.KeyTag, MaxPushKeyTagBytes):
		return fmt.Errorf("coord: a push device must name the key its session was signed under, in at most %d plain bytes",
			MaxPushKeyTagBytes)
	case !pushDeviceKeyShape().MatchString(d.Key):
		return fmt.Errorf("coord: a push device must name the public key its browser takes messages under")
	case d.AddedAt.IsZero() && !d.SeenAt.IsZero():
		return fmt.Errorf("coord: a push device being turned on is confirmed by the same write, not before it")
	case d.Removed && (d.Sealed != "" || len(d.Groups) > 0):
		return fmt.Errorf("coord: a removed push device keeps neither its address nor its groups")
	case d.Removed:
		return nil
	case d.Sealed == "" || len(d.Sealed) > MaxPushDeviceSealedBytes:
		return fmt.Errorf("coord: a push device's sealed half must be 1 to %d bytes", MaxPushDeviceSealedBytes)
	case len(d.Groups) == 0 || len(d.Groups) > MaxPushDeviceGroups:
		return fmt.Errorf("coord: a push device is told of 1 to %d groups", MaxPushDeviceGroups)
	}
	for i, group := range d.Groups {
		if !pushDeviceGroupShape().MatchString(group) || slices.Contains(d.Groups[:i], group) {
			return fmt.Errorf("coord: a push device's groups must be group names, each once")
		}
	}
	return nil
}

// ValidateAdded is [PushDevice.Validate] for a device being added, whose
// instants only the register stamps.
func (d PushDevice) ValidateAdded() error {
	if !d.AddedAt.IsZero() || !d.SeenAt.IsZero() {
		return fmt.Errorf("coord: a push device is added with no instant: the register stamps it")
	}
	return d.Validate()
}

// Read is d as a read of the revision stamped at answers it: an instant its
// write left zero is that revision's.
func (d PushDevice) Read(at Stored[InPositions]) PushDevice {
	if d.AddedAt.IsZero() {
		d.AddedAt = at
	}
	if d.SeenAt.IsZero() {
		d.SeenAt = at
	}
	return d
}

// PushDeviceClass is the key class of these records in the positions register.
const PushDeviceClass = "push_device"

// PushDeviceKey is the key of a device's record.
func PushDeviceKey(id string) string { return DocumentKey(PushDeviceClass, id) }

// PushDeviceEntryOf recovers the id from a key of this class, reporting false
// for a key of another class or one this grammar did not write.
func PushDeviceEntryOf(key string) (string, bool) {
	segments, ok := DocumentSegments(key)
	if !ok || len(segments) != 2 || segments[0] != PushDeviceClass || segments[1] == "" {
		return "", false
	}
	return segments[1], true
}

// PushDevices is the browsers the company's people are told on.
//
// Every read RAISES rather than answering empty when the store cannot be read:
// "told on no device" and "could not read" are two facts, and a sender that took
// the second for the first would tell nobody and say nothing of it.
type PushDevices interface {
	// PushDevice reads one device.
	PushDevice(ctx context.Context, id string) (PushDevice, bool, error)

	// ListPushDevices returns every device, ordered by id, removed ones
	// included.
	ListPushDevices(ctx context.Context) ([]PushDevice, error)

	// AddPushDevice writes d where its id holds no record, and reports whether
	// it did.
	AddPushDevice(ctx context.Context, d PushDevice) (bool, error)

	// UpdatePushDevice writes d at d.Version, reporting whether that version
	// still held: a device taken over, removed or ended since it was read is
	// never written back.
	UpdatePushDevice(ctx context.Context, d PushDevice) (bool, error)

	// DeletePushDevice removes d where it still holds at d.Version.
	DeletePushDevice(ctx context.Context, d PushDevice) (bool, error)
}
