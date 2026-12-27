package kv

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the issuer checks -------------------------------------------------- //

// One per sign-in through the issuer, in a bucket of its own whose age reaps what
// nothing rewrites (internal/coord's issuercheck.go).

// IssuerCheck reads one check.
func (f *FleetStore) IssuerCheck(ctx context.Context, id uuid.UUID) (coord.IssuerCheck, bool, error) {
	entry, err := f.get(ctx, f.issuerChecks, coord.IssuerCheckKey(id.String()))
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return coord.IssuerCheck{}, false, nil
	case err != nil:
		return coord.IssuerCheck{}, false, unavailable("read the issuer check of "+id.String(), err)
	}
	c, err := issuerCheckOf(id.String(), entry)
	return c, err == nil, err
}

// ListIssuerChecks returns every check, ordered by id. ONE THAT DOESN'T DECODE is left
// out and logged, the others being whole: read by itself, it is an error.
func (f *FleetStore) ListIssuerChecks(ctx context.Context) ([]coord.IssuerCheck, error) {
	var out []coord.IssuerCheck
	err := f.eachUnder(ctx, f.issuerChecks, coord.DocumentFilter(coord.IssuerCheckClass), "the issuer checks",
		func(kve jetstream.KeyValueEntry) error {
			id, ours := coord.IssuerCheckEntryOf(kve.Key())
			if !ours {
				return nil
			}
			c, err := issuerCheckOf(id, kve)
			if err != nil {
				log.WarnContext(ctx, "coord_kv_undecodable_record", "bucket", f.issuerChecks.Bucket(),
					"key", kve.Key(), "error", err.Error())
				return nil
			}
			out = append(out, c)
			return nil
		})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b coord.IssuerCheck) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
	return out, nil
}

// CreateIssuerCheck writes a new sign-in's check.
func (f *FleetStore) CreateIssuerCheck(ctx context.Context, c coord.IssuerCheck) (coord.IssuerCheck, bool, error) {
	raw, err := encodeIssuerCheck(c)
	if err != nil {
		return coord.IssuerCheck{}, false, err
	}
	version, err := f.create(ctx, f.issuerChecks, coord.IssuerCheckKey(c.ID.String()), raw)
	switch {
	case errors.Is(err, jetstream.ErrKeyExists):
		return coord.IssuerCheck{}, false, nil
	case err != nil:
		return coord.IssuerCheck{}, false, unavailable("create the issuer check of "+c.ID.String(), err)
	}
	c.Version = version
	return c, true, nil
}

// UpdateIssuerCheck writes a check at the version it was read at. No version is a lost
// race, never an unconditional write.
func (f *FleetStore) UpdateIssuerCheck(ctx context.Context, c coord.IssuerCheck) (coord.IssuerCheck, bool, error) {
	raw, err := encodeIssuerCheck(c)
	if err != nil || c.Version == 0 {
		return coord.IssuerCheck{}, false, err
	}
	version, err := f.issuerChecks.Update(ctx, coord.IssuerCheckKey(c.ID.String()), raw, c.Version)
	switch {
	case err != nil && lostUpdateRace(err):
		return coord.IssuerCheck{}, false, nil
	case err != nil:
		return coord.IssuerCheck{}, false, unavailable("update the issuer check of "+c.ID.String(), err)
	}
	c.Version = version
	return c, true, nil
}

// DeleteIssuerCheck removes a check at a version.
func (f *FleetStore) DeleteIssuerCheck(ctx context.Context, id uuid.UUID, version uint64) (bool, error) {
	if version == 0 {
		return false, nil
	}
	err := f.issuerChecks.Purge(ctx, coord.IssuerCheckKey(id.String()), jetstream.LastRevision(version))
	switch {
	case err != nil && lostUpdateRace(err):
		return false, nil
	case err != nil:
		return false, unavailable("remove the issuer check of "+id.String(), err)
	}
	return true, nil
}

// IssuerPass reads the last finished pass.
func (f *FleetStore) IssuerPass(ctx context.Context) (coord.IssuerPass, bool, error) {
	var p coord.IssuerPass
	entry, err := f.get(ctx, f.issuerChecks, coord.IssuerPassKey())
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return p, false, nil
	case err != nil:
		return p, false, unavailable("read the last pass over the issuer's sign-ins", err)
	}
	if err := json.Unmarshal(entry.Value(), &p); err != nil {
		return coord.IssuerPass{}, false, unavailable("decode the last pass over the issuer's sign-ins", err)
	}
	return p, true, nil
}

// PutIssuerPass keeps p in place of the last.
func (f *FleetStore) PutIssuerPass(ctx context.Context, p coord.IssuerPass) error {
	if err := p.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("coord/kv: encode the last pass over the issuer's sign-ins: %w", err)
	}
	if _, err := f.issuerChecks.Put(ctx, coord.IssuerPassKey(), raw); err != nil {
		return unavailable("keep the last pass over the issuer's sign-ins", err)
	}
	return nil
}

func encodeIssuerCheck(c coord.IssuerCheck) ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("coord/kv: encode the issuer check of %s: %w", c.ID, err)
	}
	return raw, nil
}

// issuerCheckOf is the check kve holds under id.
func issuerCheckOf(id string, kve jetstream.KeyValueEntry) (coord.IssuerCheck, error) {
	var c coord.IssuerCheck
	if err := json.Unmarshal(kve.Value(), &c); err != nil {
		return coord.IssuerCheck{}, unavailable("decode the issuer check of "+id, err)
	}
	c.ID, c.Version = uuid.MustParse(id), kve.Revision()
	return c, nil
}
