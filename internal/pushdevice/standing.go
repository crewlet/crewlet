package pushdevice

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/secrets"
)

// MaxUnseen is how long a device is told of what waits without its browser
// opening the dashboard once, and how long one its person removed is remembered.
//
// NINETY DAYS: somebody told of what waits on them opens it within days, so a
// browser that has not been back for a quarter is one nobody uses, or one
// somebody else does.
const MaxUnseen = 90 * 24 * time.Hour

// stands is what this node can say of a device: that it is on, or why it is
// over, or, where it cannot say, neither. key is the key messages go out under,
// "" where none do.
//
// ONE ITS PERSON REMOVED ENDS WITH THE PERSON ALONE. Its record is what keeps
// that browser off, so forgotten with their sessions, signing out everywhere
// would let the browser back on at its next sign-in.
func (d *Devices) stands(ctx context.Context, rec coord.PushDevice, key string) (on bool, over string) {
	lineage, err := uuid.Parse(rec.Session.Lineage)
	if err != nil {
		return false, "names no session"
	}
	identity, err := d.o.Identity.Resolve(ctx, rec.Session.Lineage, rec.Person)
	if rec.Removed {
		if v := session.StandingOf(rec.Person, rec.Session.Start, identity, err); v.Row == session.RowGone {
			return false, v.Detail
		}
		return false, ""
	}
	v := session.Standing(session.Bearer{Lineage: lineage, Person: rec.Person, Epoch: rec.Session.Epoch,
		Generation: rec.Session.Generation, StartPosition: rec.Session.Start}, identity, err)
	counts, known := d.o.KeyCounts(rec.Session.KeyTag)
	switch {
	case v.Row == session.RowGone && !v.Person.Found:
		return false, v.Detail
	case key != "" && rec.Key != key:
		return false, "made for a push key the company no longer has"
	case v.Row == session.RowEnded:
		return false, v.Detail
	case known && !counts:
		return false, "its session was signed under a key that ended as everybody was signed out"
	}
	// A SESSION THAT IS GONE WHILE ITS PERSON IS NOT ran out, which ends no
	// device; a node behind or stalled, or without that key, cannot say, and
	// ends none either.
	return known && (v.Row == session.RowValid || v.Row == session.RowGone), ""
}

// Sweep ends every device that is over, forgets the ones removed or unseen for
// [MaxUnseen], and seals the rest again where an older keyring key sealed them,
// so that key can be retired. It answers how many it ended.
func (d *Devices) Sweep(ctx context.Context) (int64, error) {
	all, err := d.o.Records.ListPushDevices(ctx)
	if err != nil {
		return 0, fmt.Errorf("pushdevice: list the devices: %w", err)
	}
	if len(all) == 0 {
		return 0, nil
	}
	now, err := coord.ReadStoreNow[coord.InPositions](ctx, d.o.Records)
	if err != nil {
		return 0, fmt.Errorf("pushdevice: read the devices' clock: %w", err)
	}
	key, err := d.currentKey(ctx)
	if err != nil {
		return 0, err
	}
	var ended int64
	for _, rec := range all {
		_, why := d.stands(ctx, rec, key)
		if why == "" && rec.SeenAt.StoodFor(now, MaxUnseen) {
			why = "not seen for " + MaxUnseen.String()
		}
		if why == "" {
			if why, err = d.reseal(ctx, rec); err != nil {
				return ended, err
			}
		}
		if why == "" {
			continue
		}
		var gone bool
		if gone, err = d.o.Records.DeletePushDevice(ctx, rec); err != nil {
			return ended, fmt.Errorf("pushdevice: end device %s: %w", rec.ID, err)
		}
		if gone {
			ended++
			log.InfoContext(ctx, "push_device_ended", "device", rec.ID, "person", rec.Person, "why", why)
		}
	}
	return ended, nil
}

// reseal seals a device's address again under the active key. A key this ring
// does not hold is another node's to open; one it holds that does not open the
// address never will, which it answers as why the device is over.
func (d *Devices) reseal(ctx context.Context, rec coord.PushDevice) (string, error) {
	id, ok := secrets.EnvelopeKeyID(rec.Sealed)
	if rec.Removed || ok && (id == d.o.Cipher.ActiveKeyID() || !d.o.Cipher.Holds(id)) {
		return "", nil
	}
	raw, err := d.o.Cipher.Decrypt(rec.Sealed, sealedFor(rec.ID, rec.Person))
	if err != nil {
		return "its address does not open", nil //nolint:nilerr // not opening is the answer
	}
	if rec.Sealed, err = d.o.Cipher.Encrypt(raw, sealedFor(rec.ID, rec.Person)); err != nil {
		return "", fmt.Errorf("pushdevice: seal device %s again: %w", rec.ID, err)
	}
	// A LOST RACE IS ITS BROWSER STATING IT, which sealed it under the active
	// key.
	if _, err := d.o.Records.UpdatePushDevice(ctx, rec); err != nil {
		return "", fmt.Errorf("pushdevice: write device %s: %w", rec.ID, err)
	}
	return "", nil
}

// Jobs is the sweep as the maintenance worker runs it: once for the fleet, since
// the records are one copy, and on its own horizon.
func Jobs(d *Devices) []maintenance.Job {
	if d == nil {
		return nil
	}
	return []maintenance.Job{{Name: "push_devices", Scope: maintenance.Fleet,
		Run: func(ctx context.Context, _, _ time.Time) (int64, error) { return d.Sweep(ctx) }}}
}
