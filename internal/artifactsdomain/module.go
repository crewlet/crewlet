package artifactsdomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// THE PACKAGES OF THE COMPANY'S MODULES: one row per package, by the digest the
// settings pin, naming the one object that holds it. So a node reads a module's
// definition from the company's own store, whatever became of the registry it
// was published to.
//
// ONE SUBJECT PER PACKAGE, so holding one again and removing it arbitrate: a
// removal decided before a change named the package again loses its round, and
// is decided again on a row that is no longer released.

// ModulePackage is one kept package.
type ModulePackage struct {
	// Object is the archive, its hash the digest the settings pin.
	Object objstore.Object `json:"object"`

	KeptAt time.Time `json:"kept_at"`

	// ReleasedAt is when the current settings stopped naming it, zero while
	// they do.
	ReleasedAt time.Time `json:"released_at,omitzero"`
}

// ModuleKeepPayload keeps a package, or holds a released one again.
type ModuleKeepPayload struct {
	Object objstore.Object `json:"object"`
}

// ModuleReleasePayload marks a package the current settings no longer name.
type ModuleReleasePayload struct{}

// ModuleRemovePayload removes a released package.
type ModuleRemovePayload struct{}

// ErrModuleNotKept is a package this company does not keep.
var ErrModuleNotKept = errors.New("artifactsdomain: no such module package is kept")

// ModuleSubject names one package by its archive's hash.
func ModuleSubject(hash objstore.Hash) Subject { return Subject{Kind: KindModule, ID: string(hash)} }

// ModuleScope is the closure of a read about the kept packages.
func ModuleScope() statelog.ScopeSet {
	return statelog.ScopeSet{Paths: []string{join(pathDomain, pathModule)}}
}

// ---- the writer ----------------------------------------------------------- //

// KeepModule keeps an uploaded package. One the company keeps already stays as
// it is, held again if it was released; the upload is then named by nothing and
// the collector's.
func (w *Writer) KeepModule(ctx context.Context, c Call, uploaded objstore.Object) (Written, error) {
	at := w.now()
	if err := checkPackage(uploaded); err != nil {
		return Written{}, err
	}
	if age := at.Sub(uploaded.Key.Minted()); age > objstore.RecordWithin {
		return Written{}, fmt.Errorf("%w: object %s was minted %s ago and a package is kept at most %s after its upload",
			ErrUploadStale, uploaded.Key, age.Truncate(time.Second), objstore.RecordWithin)
	}
	return w.onModule(ctx, c, OpKeep, uploaded.Hash, at, func(held ModulePackage, err error) (any, error) {
		switch {
		case errors.Is(err, ErrModuleNotKept):
			return ModuleKeepPayload{Object: uploaded}, nil
		case err != nil || held.ReleasedAt.IsZero():
			return nil, err
		}
		// THE OBJECT HELD STAYS: naming this upload of the same bytes would
		// leave the first to the collector under a reader.
		return ModuleKeepPayload{Object: held.Object}, nil
	})
}

// HoldModule holds a package the company keeps already, released or not, so a
// change that names it needs no upload. [ErrModuleNotKept] is one to fetch and
// [Writer.KeepModule].
func (w *Writer) HoldModule(ctx context.Context, c Call, hash objstore.Hash) (Written, error) {
	return w.onModule(ctx, c, OpKeep, hash, w.now(), func(held ModulePackage, err error) (any, error) {
		if err != nil || held.ReleasedAt.IsZero() {
			return nil, err
		}
		return ModuleKeepPayload{Object: held.Object}, nil
	})
}

// ReleaseModule marks a package the current settings no longer name. One
// released or gone already is left as it is.
func (w *Writer) ReleaseModule(ctx context.Context, c Call, hash objstore.Hash) (Written, error) {
	return w.onModule(ctx, c, OpRelease, hash, w.now(), func(held ModulePackage, err error) (any, error) {
		if errors.Is(err, ErrModuleNotKept) || err == nil && !held.ReleasedAt.IsZero() {
			return nil, nil
		}
		return ModuleReleasePayload{}, err
	})
}

// RemoveModule removes a package released at or before releasedBy, and leaves
// one that is held, or released since.
func (w *Writer) RemoveModule(ctx context.Context, c Call, hash objstore.Hash, releasedBy time.Time) (Written, error) {
	return w.onModule(ctx, c, OpRemove, hash, w.now(), func(held ModulePackage, err error) (any, error) {
		if errors.Is(err, ErrModuleNotKept) ||
			err == nil && (held.ReleasedAt.IsZero() || held.ReleasedAt.After(releasedBy)) {
			return nil, nil
		}
		return ModuleRemovePayload{}, err
	})
}

// onModule publishes what decide makes of the package as this node holds it,
// and nothing where it makes nothing.
func (w *Writer) onModule(ctx context.Context, c Call, op OpKind, hash objstore.Hash, at time.Time,
	decide func(ModulePackage, error) (any, error)) (Written, error) {

	if err := validCall(c); err != nil {
		return Written{}, err
	}
	if !hash.Valid() {
		return Written{}, fmt.Errorf("%w: %q is not a package's hash", ErrInvalid, hash)
	}
	subject, scope := ModuleSubject(hash), ScopeSet{Subject: true}
	opID, err := w.operation(c, string(op), subject.String(), struct{}{})
	if err != nil {
		return Written{}, err
	}
	res, err := w.publish(ctx, request(subject, scope, opID, statelog.PatternArbitrated,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			payload, refused := decide(readModuleTx(ctx, tx, hash))
			if refused != nil || payload == nil {
				return statelog.Decision{}, refused
			}
			return w.decision(stamp, c, subject, op, scope, opID, payload, at)
		}))
	return Written{Result: res}, err
}

// checkPackage refuses an object no package is.
func checkPackage(o objstore.Object) error {
	if err := o.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if o.Size <= 0 || o.Size > pack.MaxArchive {
		return fmt.Errorf("%w: a module's package is at most %d bytes, and this one is %d",
			ErrInvalid, int64(pack.MaxArchive), o.Size)
	}
	return nil
}

// ---- the applier ---------------------------------------------------------- //

// applyModule applies one record on a package's subject.
func (a *Applier) applyModule(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	payload, err := DecodeMutation(c.record)
	if err != nil {
		return 0, err
	}
	hash := c.record.Subject.ID
	var res sql.Result
	switch p := payload.(type) {
	case ModuleKeepPayload:
		if string(p.Object.Hash) != hash {
			return 0, fmt.Errorf("artifactsdomain: the record at %s keeps package %s under %s",
				c.position, p.Object.Hash, hash)
		}
		res, err = tx.ExecContext(ctx, `
			INSERT INTO module_packages (hash, object, size, kept_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (hash) DO UPDATE SET object = excluded.object, released_at = NULL`,
			hash, p.Object.Key.String(), p.Object.Size, c.at())
	case ModuleReleasePayload:
		res, err = tx.ExecContext(ctx, `
			UPDATE module_packages SET released_at = ? WHERE hash = ?`, c.at(), hash)
	case ModuleRemovePayload:
		res, err = tx.ExecContext(ctx, `
			DELETE FROM module_packages WHERE hash = ?`, hash)
	default:
		return 0, fmt.Errorf("artifactsdomain: the module record at %s carries a %T", c.position, payload)
	}
	if err != nil {
		return 0, fmt.Errorf("artifactsdomain: apply the %s of package %s at %s: %w", c.record.Op, hash,
			c.position, err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ---- the reader ----------------------------------------------------------- //

// Module answers one kept package by its hash, and [ErrModuleNotKept] for none.
// A read that names no level is served as this node stands: a hash names the
// same bytes for ever.
func (r *Reader) Module(ctx context.Context, hash objstore.Hash, fresh statelog.Freshness) (ModulePackage, error) {
	var out ModulePackage
	_, err := r.log.Read(ctx, staleFresh(fresh).Query(ModuleScope(), false), func(tx *sql.Tx) error {
		var err error
		out, err = readModuleTx(ctx, tx, hash)
		return err
	})
	return out, err
}

// ModulesPage is the most packages one read of them answers. Few companies
// keep a tenth of it.
const ModulesPage = 500

// Modules answers the kept packages after one hash, in the order of their
// hashes and at most [ModulesPage] of them.
func (r *Reader) Modules(ctx context.Context, after objstore.Hash, fresh statelog.Freshness) ([]ModulePackage, error) {
	var out []ModulePackage
	_, err := r.log.Read(ctx, staleFresh(fresh).Query(ModuleScope(), true), func(tx *sql.Tx) error {
		var err error
		out, err = readModulesTx(ctx, tx, `hash > ?`, after)
		return err
	})
	return out, err
}

func readModuleTx(ctx context.Context, tx *sql.Tx, hash objstore.Hash) (ModulePackage, error) {
	kept, err := readModulesTx(ctx, tx, `hash = ?`, hash)
	switch {
	case err != nil:
		return ModulePackage{}, err
	case len(kept) == 0:
		return ModulePackage{}, fmt.Errorf("%w: %s", ErrModuleNotKept, hash)
	}
	return kept[0], nil
}

// readModulesTx is one page of the packages whose hash stands to the one given
// as where says.
func readModulesTx(ctx context.Context, tx *sql.Tx, where string, hash objstore.Hash) ([]ModulePackage, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT hash, object, size, kept_at, released_at FROM module_packages
		WHERE `+where+` ORDER BY hash LIMIT ?`, string(hash), ModulesPage)
	if err != nil {
		return nil, fmt.Errorf("artifactsdomain: read the kept packages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ModulePackage
	for rows.Next() {
		var (
			p            ModulePackage
			hash, object string
			kept         int64
			released     sql.NullInt64
		)
		if err = rows.Scan(&hash, &object, &p.Object.Size, &kept, &released); err != nil {
			return nil, fmt.Errorf("artifactsdomain: read a kept package: %w", err)
		}
		if p.Object.Key, err = objstore.ParseKey(object); err != nil {
			return nil, fmt.Errorf("artifactsdomain: package %s names object %q: %w", hash, object, err)
		}
		p.Object.Hash, p.KeptAt = objstore.Hash(hash), store.DecodeTime(kept)
		if released.Valid {
			p.ReleasedAt = store.DecodeTime(released.Int64)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---- the declaration ------------------------------------------------------ //

// ModulePackageReferences is every kept package's archive.
//
// REQUIRED (ADR-0081), a released one included: the settings a company goes
// back to name it, and the registry it came from may be gone.
var ModulePackageReferences = objstore.ReferenceTable{
	Domain: Domain{}.Name(), Table: "module_packages",
	Key: "object", Hash: "hash", Size: "size",
	Owner:    []string{"hash"},
	Standing: objstore.Required,
	Log:      Domain{}.Stream().Name,
	Deferred: Domain{}.DeferredTable(),
	Records:  moduleRecordReferences,
}

// moduleRecordReferences is [objstore.ReferenceTable.Records] for
// [ModulePackageReferences]: a keep names its object, and a removal answers
// none for [objectRecordReferences]' reason.
func moduleRecordReferences(payload []byte) ([]objstore.RecordReference, error) {
	rec, readable, err := recordForReferences(payload)
	if err != nil || !readable || rec.Subject.Kind != KindModule || rec.Op != OpKeep {
		return nil, err
	}
	p, err := decodePayload[ModuleKeepPayload](rec)
	if err != nil {
		return nil, err
	}
	return []objstore.RecordReference{{NamedBy: rec.Subject.ID, Object: p.Object, Names: true}}, nil
}
