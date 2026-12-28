package emaildomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// AN EMAIL'S FILE holds what is too large for a row: of one that came in, the text its
// agent reads and the original as it came; of one that goes out, the finished email, what
// was asked for and what its agent had read. One file for each email, sealed under the
// company's key for email ([ContentKeyName]), and stored BEFORE the record that names it, so
// no row names a file that is nowhere. One whose record never lands is named by no row and
// collected a day later.
//
// AN EMAIL TO SEVERAL AGENTS HAS ONE FILE, which each of its rows names: 25 MB to forty
// agents would otherwise take a gigabyte. They are written by one record, so the rule that
// a key is named by one write alone holds (internal/objstore), and the file goes with the
// last of the rows.

// File is what an email's file holds.
type File struct {
	Body email.Body
	// Original is the email as it came in, Size bytes of it. One that goes out has none:
	// its body has the finished email.
	Original io.Reader
	Size     int64
}

// Files keep the files of emails.
type Files interface {
	// Keep stores f sealed, whole or not at all, and answers what a row names it by.
	Keep(ctx context.Context, f File) (objstore.Object, error)
	// Body reads what an email says, without its original.
	Body(ctx context.Context, o objstore.Object) (email.Body, error)
	// Original reads the email as it came in. What it hands out is only whole at its end.
	Original(ctx context.Context, o objstore.Object) (io.ReadCloser, error)
}

// ObjectReferences is the table whose rows keep the files of emails alive: the declaration
// internal/objstore/references collects.
//
// REQUIRED (ADR-0081): nothing builds an email again, so its file is audited and every
// backup carries it until its last row goes. So the declaration names the log a restore
// replays and how one record names the table's rows (ADR-0082).
var ObjectReferences = objstore.ReferenceTable{
	Domain: Domain{}.Name(), Table: "email_messages",
	Key: "object", Hash: "object_hash", Size: "object_size",
	Owner:    []string{"id"},
	Standing: objstore.Required,
	Log:      Domain{}.Stream().Name,
	Deferred: Domain{}.DeferredTable(),
	Records:  recordReferences,
}

// recordReferences is [objstore.ReferenceTable.Records] for [ObjectReferences]: the rows
// one record writes whole and the file each names, and the rows it deletes. A step leaves
// its email's file as it is, so it says nothing of it. A record this build can't read is
// [objstore.ErrRecordUnreadable] unless it is one of the framework's own.
func recordReferences(payload []byte) ([]objstore.RecordReference, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: a record no build reads: %w", err)
	}
	if unread := versionedFields.Unread(env.Needs); len(unread) > 0 || !env.Subject.Kind.Valid() || !env.Op.Valid() {
		if env.Subject.Kind.Valid() && env.Subject.Kind != KindBook {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: the %s record on %s needs %s, of which this build does not read %s",
			objstore.ErrRecordUnreadable, env.Op, env.Subject, words.And(env.Needs), words.And(unread))
	}
	if env.Op != OpChange {
		return nil, nil
	}
	rec, err := Decode(payload)
	if err != nil {
		return nil, err
	}
	change, err := decodePayload[Change](rec)
	if err != nil {
		return nil, err
	}
	var out []objstore.RecordReference
	for _, row := range change.Rows {
		ref := objstore.RecordReference{NamedBy: objstore.JoinOwner(row.ID), Names: row.Object != ""}
		if ref.Names {
			if ref.Object, err = row.object(); err != nil {
				return nil, err
			}
		}
		out = append(out, ref)
	}
	for _, id := range change.Gone {
		out = append(out, objstore.RecordReference{NamedBy: objstore.JoinOwner(id)})
	}
	return out, nil
}

// ObjectEstate is this domain as the object store's passes read it: a barrier on the email
// log and a read of its rows (internal/objstore/collect's Estate), through which the
// collector keeps every file a row names. It reads through the log's own read authority
// and opens nothing, so it needs no key and no book.
type ObjectEstate struct{ Log *statelog.Reader }

// Name is the domain, as [ObjectReferences] spells it.
func (ObjectEstate) Name() string { return Domain{}.Name() }

// Barrier waits until this node has applied everything the log had committed when it was
// called, and answers where that is.
func (s ObjectEstate) Barrier(ctx context.Context) (statelog.Position, error) {
	if s.Log == nil {
		return statelog.Position{}, errNoReader
	}
	served, err := s.Log.Read(ctx, statelog.Query{
		Level: statelog.ReadLinearizable, Scope: DomainScope(), Set: true,
	}, func(*sql.Tx) error { return nil })
	return served.Position, err
}

// Read runs fn over this node's rows, no earlier than at, and reports whether they cover
// every record of the domain: false while this node holds a record it could not apply,
// which the collector must read as incomplete.
func (s ObjectEstate) Read(ctx context.Context, at statelog.Position, fn func(*sql.Tx) error) (bool, error) {
	if s.Log == nil {
		return false, errNoReader
	}
	served, err := s.Log.Read(ctx, statelog.Query{
		Level: statelog.ReadStale, Scope: DomainScope(), Set: true,
		Floors: statelog.FloorAt(statelog.ReadStale, at).Floors,
	}, fn)
	return err == nil && served.Complete, err
}

// errNoReader is an object estate built without the log's read authority.
var errNoReader = errors.New("emaildomain: the object estate has no reader")
