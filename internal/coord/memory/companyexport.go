package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- company exports ----------------------------------------------------- //

// The model retries' class machinery (modelrecords.go), keyed by the export's
// zero-padded sequence number, so the sorted entries are the exports in order.

func newCompanyExports() entryRecords[coord.CompanyExport, coord.CompanyExport] {
	return entryRecords[coord.CompanyExport, coord.CompanyExport]{
		stamp: func(v coord.CompanyExport, version uint64) coord.CompanyExport {
			v.HeldUntil, v.RequestedAt = v.HeldUntil.UTC(), v.RequestedAt.UTC()
			v.EndedAt, v.ExpiresAt, v.MailedAt = v.EndedAt.UTC(), v.ExpiresAt.UTC(), v.MailedAt.UTC()
			v.DownloadedAt = v.DownloadedAt.UTC()
			v.Parts = append(v.Parts[:0:0], v.Parts...)
			v.Version = version
			return v
		},
		update: func(v *coord.CompanyExport, _ string, _ bool) coord.CompanyExport {
			if v == nil {
				return coord.CompanyExport{}
			}
			return *v
		},
	}
}

// CompanyExport reads the export numbered seq.
func (f *Fleet) CompanyExport(_ context.Context, seq uint64) (coord.CompanyExport, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.companyExports.records[coord.CompanyExportEntry(seq)]
	return e, ok, nil
}

// ListCompanyExports returns every export, oldest first.
func (f *Fleet) ListCompanyExports(context.Context) ([]coord.CompanyExport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.companyExports.sortedLocked(), nil
}

// StartCompanyExport writes e where its number holds no record, handing back
// the one held otherwise.
func (f *Fleet) StartCompanyExport(_ context.Context, e coord.CompanyExport) (coord.CompanyExport, bool, error) {
	if err := e.Validate(); err != nil {
		return coord.CompanyExport{}, false, err
	}
	if err := holdRecord(coord.CompanyExportKey(coord.CompanyExportEntry(e.Seq)), e, coord.SmallValueBytes); err != nil {
		return coord.CompanyExport{}, false, err
	}
	entry := coord.CompanyExportEntry(e.Seq)
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, ok := f.companyExports.records[entry]; ok {
		return held, false, nil
	}
	return f.companyExports.storeLocked(f, entry, e), true, nil
}

// UpdateCompanyExport writes e at e.Version; a moved or removed record is a
// lost race.
func (f *Fleet) UpdateCompanyExport(_ context.Context, e coord.CompanyExport) (coord.CompanyExport, bool, error) {
	if err := e.Validate(); err != nil {
		return coord.CompanyExport{}, false, err
	}
	if err := holdRecord(coord.CompanyExportKey(coord.CompanyExportEntry(e.Seq)), e, coord.SmallValueBytes); err != nil {
		return coord.CompanyExport{}, false, err
	}
	entry := coord.CompanyExportEntry(e.Seq)
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.companyExports.records[entry]
	if !ok || e.Version == 0 || held.Version != e.Version {
		return coord.CompanyExport{}, false, nil
	}
	return f.companyExports.storeLocked(f, entry, e), true, nil
}

// DeleteCompanyExport removes e where it still holds at e.Version.
func (f *Fleet) DeleteCompanyExport(_ context.Context, e coord.CompanyExport) (bool, error) {
	entry := coord.CompanyExportEntry(e.Seq)
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.companyExports.records[entry]
	if !ok || e.Version == 0 || held.Version != e.Version {
		return false, nil
	}
	f.companyExports.removeLocked(entry)
	return true, nil
}
