package kv

import (
	"context"
	"strconv"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- company exports ----------------------------------------------------- //

// One record per export, filed in the positions register under a class of its
// own: see internal/coord's companyexport.go. The model retries' verbs
// (modelrecords.go), over the zero-padded sequence number.

var companyExportClass = entryClass[coord.CompanyExport]{
	name:   "the company exports",
	filter: coord.DocumentFilter(coord.CompanyExportClass),
	key:    coord.CompanyExportKey,
	entry: func(key string) (string, bool) {
		seq, ok := coord.CompanyExportSeqOf(key)
		return coord.CompanyExportEntry(seq), ok
	},
	stored: func(e coord.CompanyExport, entry string, version uint64) coord.CompanyExport {
		// A RECORD DESCRIBES THE EXPORT IT IS FILED UNDER, whatever its body says.
		if seq, err := strconv.ParseUint(entry, 10, 64); err == nil {
			e.Seq = seq
		}
		e.Version = version
		e.HeldUntil, e.RequestedAt = e.HeldUntil.UTC(), e.RequestedAt.UTC()
		e.EndedAt, e.ExpiresAt, e.MailedAt = e.EndedAt.UTC(), e.ExpiresAt.UTC(), e.MailedAt.UTC()
		e.DownloadedAt = e.DownloadedAt.UTC()
		return e
	},
}

// CompanyExport reads the export numbered seq.
func (f *FleetStore) CompanyExport(ctx context.Context, seq uint64) (coord.CompanyExport, bool, error) {
	return companyExportClass.read(ctx, f, coord.CompanyExportEntry(seq))
}

// ListCompanyExports returns every export, oldest first: the entries are the
// sequence numbers zero-padded, so their order is the numbers'.
func (f *FleetStore) ListCompanyExports(ctx context.Context) ([]coord.CompanyExport, error) {
	return companyExportClass.list(ctx, f)
}

// StartCompanyExport writes e where its number holds no record, handing back
// the one held otherwise: a read, then a create, retried on a lost race.
func (f *FleetStore) StartCompanyExport(ctx context.Context, e coord.CompanyExport) (coord.CompanyExport, bool, error) {
	if err := e.Validate(); err != nil {
		return coord.CompanyExport{}, false, err
	}
	entry := coord.CompanyExportEntry(e.Seq)
	var stored coord.CompanyExport
	started := false
	settled, err := casRetry(ctx, &f.positionTrips, "start the company export "+entry, func() (bool, error) {
		held, found, err := companyExportClass.read(ctx, f, entry)
		if err != nil {
			return false, err
		}
		if found {
			stored, started = held, false
			return true, nil
		}
		var wrote bool
		stored, wrote, err = companyExportClass.create(ctx, f, entry, e)
		started = wrote
		return wrote, err
	})
	switch {
	case err != nil:
		return coord.CompanyExport{}, false, err
	case !settled:
		return coord.CompanyExport{}, false, contended("StartCompanyExport", entry)
	}
	return stored, started, nil
}

// UpdateCompanyExport writes e at e.Version; a moved or removed record is a
// lost race.
func (f *FleetStore) UpdateCompanyExport(ctx context.Context, e coord.CompanyExport) (coord.CompanyExport, bool, error) {
	if err := e.Validate(); err != nil {
		return coord.CompanyExport{}, false, err
	}
	return companyExportClass.update(ctx, f, coord.CompanyExportEntry(e.Seq), e, e.Version)
}

// DeleteCompanyExport removes e where it still holds at e.Version.
func (f *FleetStore) DeleteCompanyExport(ctx context.Context, e coord.CompanyExport) (bool, error) {
	return companyExportClass.remove(ctx, f, coord.CompanyExportEntry(e.Seq), e.Version)
}
