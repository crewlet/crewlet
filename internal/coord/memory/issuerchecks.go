package memory

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// issuerCheck is one check as the twin holds it, and when it was last written on
// the twin's clock, which its bucket's age would count from.
type issuerCheck struct {
	check   coord.IssuerCheck
	written time.Time
}

// IssuerCheck reads one check.
func (f *Fleet) IssuerCheck(_ context.Context, id uuid.UUID) (coord.IssuerCheck, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.standingCheck(id)
	return c, ok, nil
}

// ListIssuerChecks returns every check, ordered by id.
func (f *Fleet) ListIssuerChecks(context.Context) ([]coord.IssuerCheck, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.IssuerCheck, 0, len(f.issuerChecks))
	for id := range f.issuerChecks {
		if c, ok := f.standingCheck(id); ok {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b coord.IssuerCheck) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
	return out, nil
}

// CreateIssuerCheck writes a new sign-in's check.
func (f *Fleet) CreateIssuerCheck(_ context.Context, c coord.IssuerCheck) (coord.IssuerCheck, bool, error) {
	if err := c.Validate(); err != nil {
		return coord.IssuerCheck{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, held := f.standingCheck(c.ID); held {
		return coord.IssuerCheck{}, false, nil
	}
	return f.keepCheck(c), true, nil
}

// UpdateIssuerCheck writes a check at the version it was read at.
func (f *Fleet) UpdateIssuerCheck(_ context.Context, c coord.IssuerCheck) (coord.IssuerCheck, bool, error) {
	if err := c.Validate(); err != nil {
		return coord.IssuerCheck{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, ok := f.standingCheck(c.ID); !ok || held.Version != c.Version {
		return coord.IssuerCheck{}, false, nil
	}
	return f.keepCheck(c), true, nil
}

// DeleteIssuerCheck removes a check at a version.
func (f *Fleet) DeleteIssuerCheck(_ context.Context, id uuid.UUID, version uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, ok := f.standingCheck(id); !ok || held.Version != version {
		return false, nil
	}
	delete(f.issuerChecks, id)
	return true, nil
}

// IssuerPass reads the last finished pass.
func (f *Fleet) IssuerPass(context.Context) (coord.IssuerPass, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.issuerPass.Finished.IsZero() || f.storedNow().Sub(f.issuerPassWritten) >= coord.IssuerCheckRetention {
		return coord.IssuerPass{}, false, nil
	}
	return f.issuerPass, true, nil
}

// PutIssuerPass keeps p in place of the last.
func (f *Fleet) PutIssuerPass(_ context.Context, p coord.IssuerPass) error {
	if err := p.Validate(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issuerPass, f.issuerPassWritten = p, f.storedNow()
	return nil
}

// keepCheck writes c at a new version, under the twin's lock.
func (f *Fleet) keepCheck(c coord.IssuerCheck) coord.IssuerCheck {
	f.issuerCheckVersion++
	c.Version = f.issuerCheckVersion
	f.issuerChecks[c.ID] = issuerCheck{check: c, written: f.storedNow()}
	return c
}

// standingCheck is id's check within [coord.IssuerCheckRetention] of its last
// write, under the twin's lock.
func (f *Fleet) standingCheck(id uuid.UUID) (coord.IssuerCheck, bool) {
	held, ok := f.issuerChecks[id]
	if !ok || f.storedNow().Sub(held.written) >= coord.IssuerCheckRetention {
		return coord.IssuerCheck{}, false
	}
	return held.check, true
}
