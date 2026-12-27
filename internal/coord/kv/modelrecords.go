package kv

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- model retries, device sign-ins and model checks -------------------- //

// Each is one record per model entry, a positions-register class with no age
// (internal/coord's modelretry.go, devicesignin.go and modelcheck.go say why).
// They differ only in decoding, so their verbs are written once, over
// [entryClass].

// entryClass is one record class keyed by a model entry: how its keys are
// spelled and read back, and how its records are encoded.
type entryClass[T any] struct {
	// name is the class, what a failure names ("model retries").
	name string
	// filter selects the class's keys.
	filter string
	// key spells an entry's key, and entry reads one back (false for a key
	// this class did not write).
	key   func(entry string) string
	entry func(key string) (string, bool)
	// stored stamps a record with the entry its key names and the version
	// it was read or written at, and normalizes its instants: a record
	// cannot describe an entry other than the one it is filed under.
	stored func(v T, entry string, version uint64) T
	// took stamps a record read off the store with the instant the
	// register's leader stamped it ([coord.Stored]); nil for a class that
	// keeps none.
	took func(v T, at coord.Stored[coord.InPositions]) T
	// stands is a class whose record says something by being there: one this build can't read
	// is answered with whatever of it could be, where any other class raises.
	stands bool
}

var (
	retryClass = entryClass[coord.ModelRetry]{
		name:   "the model retries",
		filter: coord.DocumentFilter(coord.ModelRetryClass),
		key:    coord.ModelRetryKey,
		entry:  coord.ModelRetryEntry,
		stored: func(r coord.ModelRetry, entry string, version uint64) coord.ModelRetry {
			r.Key, r.Version, r.StoredAt = entry, version, coord.Stored[coord.InPositions]{}
			return r
		},
		took: func(r coord.ModelRetry, at coord.Stored[coord.InPositions]) coord.ModelRetry {
			r.StoredAt = at
			return r
		},
	}
	signInClass = entryClass[coord.DeviceSignIn]{
		name:   "the device sign-ins",
		filter: coord.DocumentFilter(coord.DeviceSignInClass),
		key:    coord.DeviceSignInKey,
		entry:  coord.DeviceSignInEntry,
		stored: func(s coord.DeviceSignIn, entry string, version uint64) coord.DeviceSignIn {
			s.Entry, s.Version = entry, version
			return s
		},
	}
	modelCheckClass = entryClass[coord.ModelCheck]{
		name:   "the model checks",
		filter: coord.DocumentFilter(coord.ModelCheckClass),
		key:    coord.ModelCheckKey,
		entry:  coord.ModelCheckEntry,
		stored: func(c coord.ModelCheck, entry string, version uint64) coord.ModelCheck {
			c.Entry, c.Version = entry, version
			return c
		},
	}
)

func (c entryClass[T]) encode(entry string, v T) ([]byte, error) {
	raw, err := json.Marshal(c.stored(v, entry, 0))
	if err != nil {
		return nil, fmt.Errorf("coord/kv: encode %s record of %s: %w", c.name, entry, err)
	}
	return raw, nil
}

func (c entryClass[T]) decode(entry string, kve jetstream.KeyValueEntry) (T, error) {
	var v T
	if err := json.Unmarshal(kve.Value(), &v); err != nil && !c.stands {
		return v, unavailable(fmt.Sprintf("decode %s record of %s", c.name, entry), err)
	}
	v = c.stored(v, entry, kve.Revision())
	if c.took != nil {
		v = c.took(v, stampOf[coord.InPositions](kve))
	}
	return v, nil
}

// read reads one entry's record from the stream leader.
func (c entryClass[T]) read(ctx context.Context, f *FleetStore, entry string) (T, bool, error) {
	return c.readBy(ctx, f, entry, getLatest)
}

// keyRead is a way to read a key's live value, as [getLatest] is.
type keyRead func(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue, key string) (jetstream.KeyValueEntry, error)

// readBy is [entryClass.read] with get as the way to read the key.
func (c entryClass[T]) readBy(ctx context.Context, f *FleetStore, entry string, get keyRead) (T, bool, error) {
	var zero T
	if entry == "" {
		return zero, false, fmt.Errorf("coord/kv: %s need an entry key", c.name)
	}
	kve, err := get(ctx, f.js, f.positions, c.key(entry))
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return zero, false, nil
	case err != nil:
		return zero, false, unavailable("read "+c.name+" of "+entry, err)
	}
	v, err := c.decode(entry, kve)
	if err != nil {
		return zero, false, err
	}
	return v, true, nil
}

// list reads every record of the class, ordered by entry key. A decode failure
// is RAISED; a key naming no entry is skipped, as this build files none.
func (c entryClass[T]) list(ctx context.Context, f *FleetStore) ([]T, error) {
	return c.listUnder(ctx, f, c.filter)
}

// listUnder is [entryClass.list] of the keys filter selects, a narrowing of
// the class's own filter built from its constants.
func (c entryClass[T]) listUnder(ctx context.Context, f *FleetStore, filter string) ([]T, error) {
	type row struct {
		entry string
		v     T
	}
	var rows []row
	err := f.eachUnder(ctx, f.positions, filter, c.name, func(kve jetstream.KeyValueEntry) error {
		entry, ok := c.entry(kve.Key())
		if !ok {
			return nil
		}
		v, err := c.decode(entry, kve)
		if err != nil {
			return err
		}
		rows = append(rows, row{entry, v})
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(a, b row) int { return cmp.Compare(a.entry, b.entry) })
	out := make([]T, len(rows))
	for i, r := range rows {
		out[i] = r.v
	}
	return out, nil
}

// create writes an entry's record if it has none, through [createKey] for the
// reason [FleetStore.CreateSeatPause] gives.
func (c entryClass[T]) create(ctx context.Context, f *FleetStore, entry string, v T) (T, bool, error) {
	var zero T
	raw, err := c.encode(entry, v)
	if err != nil {
		return zero, false, err
	}
	revision, err := f.create(ctx, f.positions, c.key(entry), raw)
	switch {
	case errors.Is(err, jetstream.ErrKeyExists):
		return zero, false, nil
	case err != nil:
		return zero, false, unavailable("create "+c.name+" record of "+entry, err)
	}
	return c.stored(v, entry, revision), true, nil
}

// put writes an entry's record whatever it holds.
func (c entryClass[T]) put(ctx context.Context, f *FleetStore, entry string, v T) (T, error) {
	var zero T
	raw, err := c.encode(entry, v)
	if err != nil {
		return zero, err
	}
	revision, err := f.positions.Put(ctx, c.key(entry), raw)
	if err != nil {
		return zero, unavailable("put "+c.name+" record of "+entry, err)
	}
	return c.stored(v, entry, revision), nil
}

// update writes an entry's record at the version it was read at. No version is
// a lost race, never an unconditional write, for
// [FleetStore.UpdateSeatPause]'s reason.
func (c entryClass[T]) update(ctx context.Context, f *FleetStore, entry string, v T, version uint64) (T, bool, error) {
	var zero T
	if version == 0 {
		return zero, false, nil
	}
	raw, err := c.encode(entry, v)
	if err != nil {
		return zero, false, err
	}
	revision, err := f.positions.Update(ctx, c.key(entry), raw, version)
	switch {
	case err != nil && lostUpdateRace(err):
		return zero, false, nil
	case err != nil:
		return zero, false, unavailable("update "+c.name+" record of "+entry, err)
	}
	return c.stored(v, entry, revision), true, nil
}

// remove purges an entry's record at a version: PURGE rather than delete, on
// the register's standing rule ([FleetStore.DeleteSeatPause]).
func (c entryClass[T]) remove(ctx context.Context, f *FleetStore, entry string, version uint64) (bool, error) {
	if entry == "" {
		return false, fmt.Errorf("coord/kv: %s need an entry key", c.name)
	}
	if version == 0 {
		return false, nil
	}
	err := f.positions.Purge(ctx, c.key(entry), jetstream.LastRevision(version))
	switch {
	case err == nil:
		return true, nil
	case lostUpdateRace(err):
		return false, nil
	default:
		return false, unavailable("remove "+c.name+" record of "+entry, err)
	}
}

// watchEntries streams every record, the marker, then every change, with
// [FleetStore.WatchSeatPauses]'s certified first answer and revision filter.
// deliver builds one update: the record (nil on a removal) and its entry, or
// the marker.
func watchEntries[T, U any](ctx context.Context, f *FleetStore, c entryClass[T],
	deliver func(v *T, entry string, current bool) U) (<-chan U, error) {

	current, w, err := watchUnder(ctx, f.js, f.positions, c.filter, c.name)
	if err != nil {
		return nil, err
	}
	held := make(map[string]uint64, len(current))
	answer := make([]U, 0, len(current)+1)
	for _, key := range slices.Sorted(maps.Keys(current)) {
		kve := current[key]
		held[key] = kve.Revision()
		entry, ok := c.entry(key)
		if !ok || kve.Operation() != jetstream.KeyValuePut {
			continue
		}
		v, err := c.decode(entry, kve)
		if err != nil {
			_ = w.Stop()
			return nil, err
		}
		answer = append(answer, deliver(&v, entry, false))
	}
	answer = append(answer, deliver(nil, "", true))

	out := make(chan U)
	go func() {
		defer close(out)
		defer func() { _ = w.Stop() }()
		send := func(u U) bool {
			select {
			case out <- u:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for _, u := range answer {
			if !send(u) {
				return
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case kve, ok := <-w.Updates():
				if !ok {
					return
				}
				if kve == nil {
					continue
				}
				entry, ok := c.entry(kve.Key())
				if !ok {
					continue
				}
				if r, seen := held[kve.Key()]; seen && kve.Revision() <= r {
					continue
				}
				held[kve.Key()] = kve.Revision()
				var record *T
				if op := kve.Operation(); op != jetstream.KeyValueDelete && op != jetstream.KeyValuePurge {
					v, err := c.decode(entry, kve)
					if err != nil {
						log.WarnContext(ctx, "model_record_undecodable", "class", c.name,
							"entry", entry, "error", err.Error())
						return
					}
					record = &v
				}
				if !send(deliver(record, entry, false)) {
					return
				}
			}
		}
	}()
	return out, nil
}

// ModelRetry reads one entry's retry.
func (f *FleetStore) ModelRetry(ctx context.Context, entry string) (coord.ModelRetry, bool, error) {
	return retryClass.read(ctx, f, entry)
}

// ListModelRetries returns every retry, ordered by entry key.
func (f *FleetStore) ListModelRetries(ctx context.Context) ([]coord.ModelRetry, error) {
	return retryClass.list(ctx, f)
}

// PutModelRetry records a retry over whatever the entry holds: the latest
// write in the register's order stands, whose clear is a superset of every
// earlier one's (internal/coord's modelretry.go).
func (f *FleetStore) PutModelRetry(ctx context.Context, r coord.ModelRetry) (coord.ModelRetry, error) {
	if err := r.Validate(); err != nil {
		return coord.ModelRetry{}, err
	}
	return retryClass.put(ctx, f, r.Key, r)
}

// DeleteModelRetry removes an entry's retry at a version.
func (f *FleetStore) DeleteModelRetry(ctx context.Context, entry string, version uint64) (bool, error) {
	return retryClass.remove(ctx, f, entry, version)
}

// WatchModelRetries streams every retry, the marker, then every change.
func (f *FleetStore) WatchModelRetries(ctx context.Context) (<-chan coord.ModelRetryUpdate, error) {
	return watchEntries(ctx, f, retryClass,
		func(v *coord.ModelRetry, entry string, current bool) coord.ModelRetryUpdate {
			return coord.ModelRetryUpdate{Retry: v, Key: entry, Current: current}
		})
}

// DeviceSignIn reads one entry's session.
func (f *FleetStore) DeviceSignIn(ctx context.Context, entry string) (coord.DeviceSignIn, bool, error) {
	return signInClass.read(ctx, f, entry)
}

// ListDeviceSignIns returns every session, ordered by entry key.
func (f *FleetStore) ListDeviceSignIns(ctx context.Context) ([]coord.DeviceSignIn, error) {
	return signInClass.list(ctx, f)
}

// CreateDeviceSignIn writes a session for an entry that has no record.
func (f *FleetStore) CreateDeviceSignIn(ctx context.Context, s coord.DeviceSignIn) (coord.DeviceSignIn, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.DeviceSignIn{}, false, err
	}
	return signInClass.create(ctx, f, s.Entry, s)
}

// UpdateDeviceSignIn writes a session at the version it was read at.
func (f *FleetStore) UpdateDeviceSignIn(ctx context.Context, s coord.DeviceSignIn) (coord.DeviceSignIn, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.DeviceSignIn{}, false, err
	}
	return signInClass.update(ctx, f, s.Entry, s, s.Version)
}

// DeleteDeviceSignIn removes an entry's session at a version.
func (f *FleetStore) DeleteDeviceSignIn(ctx context.Context, entry string, version uint64) (bool, error) {
	return signInClass.remove(ctx, f, entry, version)
}

// WatchDeviceSignIns streams every session, the marker, then every change.
func (f *FleetStore) WatchDeviceSignIns(ctx context.Context) (<-chan coord.DeviceSignInUpdate, error) {
	return watchEntries(ctx, f, signInClass,
		func(v *coord.DeviceSignIn, entry string, current bool) coord.DeviceSignInUpdate {
			return coord.DeviceSignInUpdate{SignIn: v, Entry: entry, Current: current}
		})
}

// ModelCheck reads one entry's check.
func (f *FleetStore) ModelCheck(ctx context.Context, entry string) (coord.ModelCheck, bool, error) {
	return modelCheckClass.read(ctx, f, entry)
}

// ListModelChecks returns every check, ordered by entry key.
func (f *FleetStore) ListModelChecks(ctx context.Context) ([]coord.ModelCheck, error) {
	return modelCheckClass.list(ctx, f)
}

// CreateModelCheck writes a check for an entry that has no record.
func (f *FleetStore) CreateModelCheck(ctx context.Context, c coord.ModelCheck) (coord.ModelCheck, bool, error) {
	if err := c.Validate(); err != nil {
		return coord.ModelCheck{}, false, err
	}
	return modelCheckClass.create(ctx, f, c.Entry, c)
}

// UpdateModelCheck writes a check at the version it was read at.
func (f *FleetStore) UpdateModelCheck(ctx context.Context, c coord.ModelCheck) (coord.ModelCheck, bool, error) {
	if err := c.Validate(); err != nil {
		return coord.ModelCheck{}, false, err
	}
	return modelCheckClass.update(ctx, f, c.Entry, c, c.Version)
}

// DeleteModelCheck removes an entry's check at a version.
func (f *FleetStore) DeleteModelCheck(ctx context.Context, entry string, version uint64) (bool, error) {
	return modelCheckClass.remove(ctx, f, entry, version)
}
