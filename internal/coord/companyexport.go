package coord

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/objstore"
)

// THE COMPANY'S EXPORTS (ADR-0206): one record per export of the company's
// agents, history and files into one archive, from its start until the
// maintenance sweep forgets it once expired. Fleet-wide, because the node that
// builds an archive may be gone before it is fetched, and any node serves it.
// The archive is parts in the object store that only this record names; the
// object collector reads these records beside the reference tables. The
// recipient and the link's secret are sealed under the fleet keyring. It lives
// in the positions register.
//
// ONE AT A TIME: an export is keyed by its sequence number, and a start
// creates the record one past the newest only where no record holds that
// number, so of two starts racing for it one is written.

// CompanyExportState is where an export stands.
type CompanyExportState string

// The states.
const (
	// CompanyExportBuilding is an archive being built, or waiting for a node
	// to take its build up again.
	CompanyExportBuilding CompanyExportState = "building"
	// CompanyExportReady is an archive whose every part is stored, fetchable
	// until it expires.
	CompanyExportReady CompanyExportState = "ready"
	// CompanyExportFailed is an export that ended without an archive, saying
	// why.
	CompanyExportFailed CompanyExportState = "failed"
)

// Valid reports whether s is a state this build writes.
func (s CompanyExportState) Valid() bool {
	return s == CompanyExportBuilding || s == CompanyExportReady || s == CompanyExportFailed
}

// CompanyExportByOperate is the requester of an export the deployment asked
// for through its operate grant; a person's export names their id.
const CompanyExportByOperate = "operate"

// The bounds every record is held to.
const (
	// MaxCompanyExportParts is the most parts one archive is cut into: the
	// widest record, every part named, stays inside a small value.
	MaxCompanyExportParts = 64
	// MaxCompanyExportSealedBytes bounds the sealed recipient and secret:
	// a person's id and a secret, sealed, are under half of it.
	MaxCompanyExportSealedBytes = 1 << 10
)

// CompanyExport is one export of the company.
type CompanyExport struct {
	// Seq orders the company's exports and keys the record. Never reused
	// while the record stands.
	Seq uint64 `json:"seq"`
	// ID is the export's id: what the API answers and the link names.
	ID uuid.UUID `json:"id"`
	// State is where it stands; Failure says why a failed one ended, in
	// the export's own word.
	State   CompanyExportState `json:"state"`
	Failure string             `json:"failure,omitempty"`
	// By is who asked: [CompanyExportByOperate], or a person's id.
	By string `json:"by"`
	// Sealed is the recipient (a person's id; their address is the
	// identity directory's) and the link's secret, sealed under the fleet
	// keyring.
	Sealed string `json:"sealed"`
	// Verifier is the lowercase hex SHA-256 a presented link is held to,
	// so the secret itself is never compared from the record.
	Verifier string `json:"verifier"`
	// Holder is the node building it and HeldUntil when its claim lapses
	// by the holder's clock, both empty while no node holds it (a peer
	// judges the lapse on its own clock: internal/companyexport); Attempts
	// counts the builds begun and not handed back.
	Holder    string    `json:"holder,omitempty"`
	HeldUntil time.Time `json:"held_until,omitzero"`
	Attempts  int       `json:"attempts,omitempty"`
	// Parts are the archive's bytes in order, each an object of the store.
	Parts []objstore.Object `json:"parts,omitempty"`
	// RequestedAt is when it was asked for, EndedAt when it became ready or
	// failed, and ExpiresAt when its link stops working and the record
	// becomes the maintenance sweep's to forget.
	RequestedAt time.Time `json:"requested_at"`
	EndedAt     time.Time `json:"ended_at,omitzero"`
	ExpiresAt   time.Time `json:"expires_at,omitzero"`
	// MailedAt is when the ready export's link was queued to its recipient
	// through the platform mail hook, zero until then: every node with a
	// hook queues a ready one that was not.
	MailedAt time.Time `json:"mailed_at,omitzero"`
	// DownloadedAt is when a download of the ready archive last began, by
	// the serving node's clock, zero before the first: the record outlives
	// its expiry only while that download may still read.
	DownloadedAt time.Time `json:"downloaded_at,omitzero"`
	// Version is the store's version of the record as it was read. Not on
	// the wire.
	Version uint64 `json:"-"`
}

// Size is the archive's bytes, every part summed.
func (e CompanyExport) Size() int64 {
	var n int64
	for _, p := range e.Parts {
		n += p.Size
	}
	return n
}

// companyExportFailureShape is a failure's word, compiled at first use.
var companyExportFailureShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
})

// companyExportVerifierShape is a SHA-256 in lowercase hex.
var companyExportVerifierShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9a-f]{64}$`)
})

// Validate refuses a record that is not the shape this file promises.
func (e CompanyExport) Validate() error {
	switch {
	case e.Seq == 0:
		return errors.New("coord: a company export's sequence number starts at 1")
	case e.ID == uuid.Nil:
		return errors.New("coord: a company export needs its id")
	case !e.State.Valid():
		return fmt.Errorf("coord: a company export's state %q is none of building, ready or failed", e.State)
	case e.By != CompanyExportByOperate && uuid.Validate(e.By) != nil:
		return fmt.Errorf("coord: a company export is asked for by %q or a person's id", CompanyExportByOperate)
	case e.Sealed == "" || len(e.Sealed) > MaxCompanyExportSealedBytes:
		return fmt.Errorf("coord: a company export's sealed recipient must be 1 to %d bytes",
			MaxCompanyExportSealedBytes)
	case !companyExportVerifierShape().MatchString(e.Verifier):
		return errors.New("coord: a company export's verifier must be a SHA-256 in lowercase hex")
	case (e.Holder == "") != e.HeldUntil.IsZero() || !plainWithin(e.Holder, MaxNodeIDBytes):
		return fmt.Errorf("coord: a company export's holder is a node id of at most %d plain bytes, "+
			"with when its claim lapses", MaxNodeIDBytes)
	case e.Attempts < 0:
		return errors.New("coord: a company export's attempts cannot be negative")
	case len(e.Parts) > MaxCompanyExportParts:
		return fmt.Errorf("coord: a company export has at most %d parts", MaxCompanyExportParts)
	case e.RequestedAt.IsZero():
		return errors.New("coord: a company export needs when it was asked for")
	}
	for i, p := range e.Parts {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("coord: a company export's part %d: %w", i+1, err)
		}
	}
	return e.validateState()
}

// validateState holds each state to the fields it carries: a building export
// has not ended, been mailed or been downloaded, a ready one names its parts, a failed one
// says why, and an ended one expires no sooner than it ended (a start past
// the exports kept expires the oldest at once).
func (e CompanyExport) validateState() error {
	building := e.State == CompanyExportBuilding
	switch {
	case building && (!e.EndedAt.IsZero() || !e.ExpiresAt.IsZero() || e.Failure != "" || !e.MailedAt.IsZero() ||
		!e.DownloadedAt.IsZero()):
		return errors.New("coord: a building company export has not ended, expired, failed, been mailed " +
			"or been downloaded")
	case !building && (e.EndedAt.IsZero() || e.ExpiresAt.IsZero() || e.ExpiresAt.Before(e.EndedAt) ||
		e.Holder != ""):
		return errors.New("coord: an ended company export has when it ended, expires no sooner, " +
			"and no holder")
	case e.State == CompanyExportReady && (len(e.Parts) == 0 || e.Failure != ""):
		return errors.New("coord: a ready company export names its parts and no failure")
	case e.State == CompanyExportFailed && !companyExportFailureShape().MatchString(e.Failure):
		return errors.New("coord: a failed company export says why in one lowercase word")
	}
	return nil
}

// CompanyExportClass is the key class of these records in the positions register.
const CompanyExportClass = "company_export"

// CompanyExportEntry is the entry of the export numbered seq: zero-padded, so
// entries list in the numbers' order.
func CompanyExportEntry(seq uint64) string { return fmt.Sprintf("%020d", seq) }

// CompanyExportKey is the key of the export whose entry is entry
// ([CompanyExportEntry]).
func CompanyExportKey(entry string) string { return DocumentKey(CompanyExportClass, entry) }

// CompanyExportSeqOf recovers the sequence number from a key of this class,
// reporting false for a key of another class or one this grammar did not write.
func CompanyExportSeqOf(key string) (uint64, bool) {
	segments, ok := DocumentSegments(key)
	if !ok || len(segments) != 2 || segments[0] != CompanyExportClass || len(segments[1]) != 20 {
		return 0, false
	}
	seq, err := strconv.ParseUint(segments[1], 10, 64)
	if err != nil || seq == 0 {
		return 0, false
	}
	return seq, true
}

// CompanyExports is the company's exports.
//
// Every read RAISES rather than answering empty when the store cannot be read:
// "no export" and "could not read" are two facts, and the object collector
// that took the second for the first would delete an archive being fetched.
type CompanyExports interface {
	// CompanyExport reads the export numbered seq.
	CompanyExport(ctx context.Context, seq uint64) (CompanyExport, bool, error)

	// ListCompanyExports returns every export the record holds, oldest
	// first.
	ListCompanyExports(ctx context.Context) ([]CompanyExport, error)

	// StartCompanyExport writes e where its number holds no record, and
	// reports whether it did; where one is held, that one is handed back
	// unchanged, so of two starts racing for one number, one is written.
	StartCompanyExport(ctx context.Context, e CompanyExport) (CompanyExport, bool, error)

	// UpdateCompanyExport writes e at e.Version, reporting whether that
	// version still held: of any number of nodes that read one version, one
	// claims its build, and an export removed since is never written back.
	UpdateCompanyExport(ctx context.Context, e CompanyExport) (CompanyExport, bool, error)

	// DeleteCompanyExport removes e where it still holds at e.Version.
	DeleteCompanyExport(ctx context.Context, e CompanyExport) (bool, error)
}

// CompanyExportParts lists every object the company's export records name, in
// record order: what the object collector keeps (ADR-0206). An unread store
// raises, never answering no parts.
func CompanyExportParts(ctx context.Context, exports CompanyExports) ([]objstore.Key, error) {
	all, err := exports.ListCompanyExports(ctx)
	if err != nil {
		return nil, err
	}
	var keys []objstore.Key
	for _, e := range all {
		for _, p := range e.Parts {
			keys = append(keys, p.Key)
		}
	}
	return keys, nil
}
