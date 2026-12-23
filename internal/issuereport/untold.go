package issuereport

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// standsFor is how long a defect counts as one the engine has after its record was
// last written: a week, long past the day after which one that goes on is written
// again ([keptAfresh], [failedRetryAfter]), and short enough that one an update ended
// is soon let go of.
const standsFor = 7 * 24 * time.Hour

// Defect is a defect of the engine's own that the project has not been told of.
type Defect struct {
	Fingerprint string
	// Title is its class's in the catalogue: the engine's own words.
	Title string
	// FirstAt is when a node first found it, on that node's clock: shown, never judged.
	FirstAt time.Time
	// Held is one that somebody outside the company may be able to cause, so no public
	// issue may tell of it.
	Held bool
}

// Untold is every defect met in the last [standsFor] that only the company knows of:
// one it sends no report of, one whose report the relay never took, and one held. One
// on its way to the relay, or with an issue already, is the project's.
func (r *Reporter) Untold(ctx context.Context) ([]Defect, error) {
	all, err := r.cfg.Store.ListIssueReports(ctx)
	if err != nil {
		return nil, err
	}
	stored, err := coord.ReadStoreNow[coord.InPositions](ctx, r.cfg.Store)
	if err != nil {
		return nil, err
	}
	var out []Defect
	for _, rec := range all {
		untold := rec.Status == coord.IssueReportHeld || rec.Issue == "" &&
			(rec.Status == coord.IssueReportUnsent || rec.Status == coord.IssueReportFailed)
		if untold && !rec.StoredAt.StoodFor(stored, standsFor) {
			out = append(out, Defect{Fingerprint: rec.Fingerprint, Title: titleOf(rec.Class), FirstAt: rec.FirstAt,
				Held: rec.Status == coord.IssueReportHeld})
		}
	}
	return out, nil
}

// titleOf is a class's title, its id where a newer build's class is not in this one's
// catalogue.
func titleOf(class string) string {
	if entry, ok := entryOf(Class(class)); ok {
		return entry.Title
	}
	return class
}
