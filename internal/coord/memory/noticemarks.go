package memory

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// noticeMark is one mark as the twin holds it, and when it was last written on
// the twin's clock, which its bucket's age would count from.
type noticeMark struct {
	at      fleettime.Happened
	written time.Time
}

// MarkNotice records a notice, keeping the later of it and what key holds.
func (f *Fleet) MarkNotice(_ context.Context, key string, at fleettime.Happened) error {
	if err := coord.ValidateNoticeMark(key, at); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, ok := f.standingNotice(key); ok {
		at = at.Later(held)
	}
	f.notices[key] = noticeMark{at: at, written: f.storedNow()}
	return nil
}

// NoticeMark reads a mark.
func (f *Fleet) NoticeMark(_ context.Context, key string) (fleettime.Happened, bool, error) {
	if key == "" {
		return fleettime.Happened{}, false, errors.New("coord/memory: a notice mark is read by what a notice names")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	at, ok := f.standingNotice(key)
	return at, ok, nil
}

// standingNotice is key's mark within [coord.NoticeMarkRetention] of its last
// write, under the twin's lock.
func (f *Fleet) standingNotice(key string) (fleettime.Happened, bool) {
	held, ok := f.notices[key]
	if !ok || f.storedNow().Sub(held.written) >= coord.NoticeMarkRetention {
		return fleettime.Happened{}, false
	}
	return held.at, true
}
