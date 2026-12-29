package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the stop of email ---------------------------------------------------- //

// The company's one record of its email being stopped, and the one of what the log of its emails
// lost, in a positions-register class of their own (internal/coord's emailstop.go), over [entryClass].

var emailStopClass = entryClass[coord.EmailStop]{
	name:   "the stop of email",
	filter: coord.DocumentFilter(coord.EmailStopClass),
	key:    coord.EmailStopEntryKey,
	entry:  coord.EmailStopEntryOf,
	stored: func(s coord.EmailStop, _ string, version uint64) coord.EmailStop {
		s = s.UTC()
		s.Version = version
		return s
	},
	stands: true,
}

var emailLossClass = entryClass[coord.EmailLosses]{
	name:   "what the log of emails lost",
	filter: coord.DocumentFilter(coord.EmailStopClass),
	key:    coord.EmailStopEntryKey,
	entry:  coord.EmailLossEntryOf,
	stored: func(l coord.EmailLosses, _ string, version uint64) coord.EmailLosses {
		l = l.UTC()
		l.Version = version
		return l
	},
}

// emailStopEntry is the stop's entry, as its key names it.
func emailStopEntry() string {
	entry, _ := coord.EmailStopEntryOf(coord.EmailStopKey())
	return entry
}

// EmailStop reads the stop of the company's email.
func (f *FleetStore) EmailStop(ctx context.Context) (coord.EmailStop, bool, error) {
	return emailStopClass.read(ctx, f, emailStopEntry())
}

// CreateEmailStop stops email where nobody has.
func (f *FleetStore) CreateEmailStop(ctx context.Context, s coord.EmailStop) (coord.EmailStop, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.EmailStop{}, false, err
	}
	return emailStopClass.create(ctx, f, emailStopEntry(), s)
}

// ReplaceEmailStop puts s in the place of the stop read at version.
func (f *FleetStore) ReplaceEmailStop(ctx context.Context, s coord.EmailStop, version uint64) (coord.EmailStop, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.EmailStop{}, false, err
	}
	return emailStopClass.update(ctx, f, emailStopEntry(), s, version)
}

// DeleteEmailStop lifts the stop read at version.
func (f *FleetStore) DeleteEmailStop(ctx context.Context, version uint64) (bool, error) {
	return emailStopClass.remove(ctx, f, emailStopEntry(), version)
}

// WatchEmailStop streams the stop, the marker, then every change.
func (f *FleetStore) WatchEmailStop(ctx context.Context) (<-chan coord.EmailStopUpdate, error) {
	return watchEntries(ctx, f, emailStopClass,
		func(v *coord.EmailStop, _ string, current bool) coord.EmailStopUpdate {
			return coord.EmailStopUpdate{Stop: v, Current: current}
		})
}

// emailLossEntry is the entry of what the log lost, as its key names it.
func emailLossEntry() string {
	entry, _ := coord.EmailLossEntryOf(coord.EmailLossKey())
	return entry
}

// EmailLosses reads which losses of the log of emails are answered.
func (f *FleetStore) EmailLosses(ctx context.Context) (coord.EmailLosses, error) {
	l, _, err := emailLossClass.read(ctx, f, emailLossEntry())
	return l, err
}

// SetEmailLosses writes which are answered at the version they were read at.
func (f *FleetStore) SetEmailLosses(ctx context.Context, l coord.EmailLosses) (bool, error) {
	if err := l.Validate(); err != nil {
		return false, err
	}
	if l.Version == 0 {
		_, written, err := emailLossClass.create(ctx, f, emailLossEntry(), l)
		return written, err
	}
	_, written, err := emailLossClass.update(ctx, f, emailLossEntry(), l, l.Version)
	return written, err
}
