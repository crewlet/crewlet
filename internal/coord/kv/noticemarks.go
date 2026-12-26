package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// ---- the issuer's notice marks ------------------------------------------ //

// noticeMarkRecord is one mark as the bucket holds it.
type noticeMarkRecord struct {
	At fleettime.Happened `json:"at"`
}

// MarkNotice records a notice in a bucket of its own (internal/coord's
// noticemark.go). ALWAYS A WRITE, also where the key holds a later instant: the
// bucket ages a record from its last write, and the mark stands its whole time
// from this notice.
func (f *FleetStore) MarkNotice(ctx context.Context, key string, at fleettime.Happened) error {
	if err := coord.ValidateNoticeMark(key, at); err != nil {
		return err
	}
	// A BUCKET SOMEBODY MADE WITH A SHORTER AGE drops the mark early, so it is
	// refused, as a claim longer than its bucket's age is.
	if f.maxNotice > 0 && f.maxNotice < coord.NoticeMarkRetention {
		return fmt.Errorf("coord/kv: a notice mark stands %v and its bucket keeps a record %v: %w",
			coord.NoticeMarkRetention, f.maxNotice, coord.ErrTTLTooLong)
	}
	encoded := encodeKey(key)
	settled, err := casRetry(ctx, &f.noticeTrips, "mark the issuer's notice", func() (bool, error) {
		value, err := json.Marshal(noticeMarkRecord{At: at})
		if err != nil {
			return false, fmt.Errorf("coord/kv: encode the notice mark: %w", err)
		}
		_, err = f.create(ctx, f.notices, encoded, value)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, jetstream.ErrKeyExists) {
			return false, unavailable("mark the issuer's notice", err)
		}
		entry, err := f.get(ctx, f.notices, encoded)
		switch {
		case errors.Is(err, jetstream.ErrKeyNotFound):
			// It aged out since the create met it: ask again.
			return false, nil
		case err != nil:
			return false, unavailable("read the notice mark", err)
		}
		var held noticeMarkRecord
		if err := json.Unmarshal(entry.Value(), &held); err != nil {
			return false, fmt.Errorf("coord/kv: decode the notice mark: %w", err)
		}
		if value, err = json.Marshal(noticeMarkRecord{At: at.Later(held.At)}); err != nil {
			return false, fmt.Errorf("coord/kv: encode the notice mark: %w", err)
		}
		_, err = f.notices.Update(ctx, encoded, value, entry.Revision())
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, jetstream.ErrKeyRevisionMismatch):
			return false, nil
		default:
			return false, unavailable("move the notice mark forward", err)
		}
	})
	switch {
	case err != nil:
		return err
	case !settled:
		return contended("mark", key)
	}
	return nil
}

// NoticeMark reads a mark from the bucket's leader ([FleetStore.get]).
func (f *FleetStore) NoticeMark(ctx context.Context, key string) (fleettime.Happened, bool, error) {
	if key == "" {
		return fleettime.Happened{}, false, errors.New("coord/kv: a notice mark is read by what a notice names")
	}
	entry, err := f.get(ctx, f.notices, encodeKey(key))
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return fleettime.Happened{}, false, nil
	case err != nil:
		return fleettime.Happened{}, false, unavailable("read the notice mark", err)
	}
	var held noticeMarkRecord
	if err := json.Unmarshal(entry.Value(), &held); err != nil {
		return fleettime.Happened{}, false, fmt.Errorf("coord/kv: decode the notice mark: %w", err)
	}
	return held.At, true, nil
}
