package statelogtest

import (
	"fmt"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// Stamping is every contract a domain can break in the fields it states its
// records need, checked by encoding records and reading their envelopes back.
// An older build applies a record needing nothing it does not read and retains
// any other, so the statement is a promise to the previous build, checkable
// only from the record's bytes. Both failures are silent until a rolling
// upgrade: a new field left unnamed is dropped by an older node, whose rows
// then diverge for good; one named and not carried has every older node retain
// the record, with everything its scope meets.
//
// Exported and returning errors for [Declaration]'s reason.
func Stamping(c Candidate) []error {
	var out []error
	out = append(out, stampsBaseRecords(c)...)
	return append(out, stampsCarriedFields(c)...)
}

// stampsBaseRecords: a record carrying no versioned field names none, so every
// build reads it. The exception is a kind added after the base format, a value
// of a field every record carries ([statelog.VersionedField.Equals]): its
// record names that row, since naming none would hand it to builds with no
// applier for the kind. The field table decides this, not the suite.
func stampsBaseRecords(c Candidate) []error {
	name := c.Domain.Name()
	var out []error
	for _, kind := range c.Kinds {
		body, err := c.Encode(kind, "suite-object", "suite-stamp-"+kind, nil)
		if err != nil {
			out = append(out, fmt.Errorf("%s could not encode a %s record with "+
				"what it needs left to the encoder: %w", name, kind, err))
			continue
		}
		env, err := c.Domain.Envelope(body)
		if err != nil {
			out = append(out, fmt.Errorf("%s: envelope a %s record: %w", name, kind, err))
			continue
		}
		carried, err := c.Domain.RecordFields().Carried(env.Op, body)
		if err != nil {
			out = append(out, fmt.Errorf("%s: read a %s record against its own "+
				"field table: %w", name, kind, err))
			continue
		}
		if !slices.Equal(env.Needs, carried) {
			out = append(out, fmt.Errorf("%s wrote a %s record that states it needs %q "+
				"and carries %q — a field named and not carried has every older build "+
				"retain the record, and one carried and not named has it applied "+
				"without the field", name, kind, env.Needs, carried))
		}
	}
	return out
}

// stampsCarriedFields: a record carrying a versioned field names it, and names
// nothing it does not carry: retained by every build that does not read the
// field, applied by this one. A retired field is carried by no record, so the
// candidate is asked for none.
func stampsCarriedFields(c Candidate) []error {
	name := c.Domain.Name()
	fields := c.Domain.RecordFields()
	var out []error
	live := slices.ContainsFunc(fields, func(f statelog.VersionedField) bool { return !f.Retired })
	if live && c.Carrying == nil {
		return append(out, fmt.Errorf("%s declares versioned fields and no "+
			"record carrying one", name))
	}
	for _, field := range fields {
		if field.Retired {
			continue
		}
		body, err := c.Carrying(field)
		if err != nil {
			out = append(out, fmt.Errorf("%s could not encode a record carrying "+
				"%s: %w", name, field.Name, err))
			continue
		}
		env, err := c.Domain.Envelope(body)
		if err != nil {
			out = append(out, fmt.Errorf("%s: envelope a record carrying %s: %w",
				name, field.Name, err))
			continue
		}
		carried, err := fields.Carried(env.Op, body)
		if err != nil {
			out = append(out, fmt.Errorf("%s: read a record carrying %s against its "+
				"own field table: %w", name, field.Name, err))
			continue
		}
		switch {
		case !slices.Contains(env.Needs, field.Name):
			out = append(out, fmt.Errorf("%s wrote a record carrying %s that names "+
				"only %q, and a build without the field would decode it, drop the "+
				"field and apply the rest; either the encoder ignores the field "+
				"table or the table's path %v is not where the encoder writes the "+
				"field", name, field.Name, env.Needs, field.Path))
		case !slices.Equal(env.Needs, carried):
			out = append(out, fmt.Errorf("%s wrote a record carrying %q that states "+
				"it needs %q — every build that could read it and does not read the "+
				"rest retains it anyway", name, carried, env.Needs))
		}
	}
	return out
}

// runVersions reports what [Stamping] found, one invariant per case.
func runVersions(t *testing.T, new Factory) {
	t.Helper()
	t.Run("a record without a new field names none", func(t *testing.T) {
		c := new(t)
		requireKinds(t, c)
		for _, err := range stampsBaseRecords(c) {
			t.Error(err)
		}
	})
	t.Run("a record carrying a new field is retained, not applied, by a build that cannot read it", func(t *testing.T) {
		for _, err := range stampsCarriedFields(new(t)) {
			t.Error(err)
		}
	})
}
