package queries

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/issuereport"
)

// IssueReportReader reads the defects the engine found in itself, as the reporter
// keeps them, and what a report of each class would say.
type IssueReportReader interface {
	Enabled() bool
	Inert() issuereport.InertReason
	List(ctx context.Context) ([]issuereport.Row, error)
	Previews(ctx context.Context) ([]issuereport.Preview, error)
	// Untold is those the project has not been told of, for the Advisor.
	Untold(ctx context.Context) ([]issuereport.Defect, error)
}

// IssueReportsAnswer is `issue_reports`: what Settings › Diagnostics shows. Both
// lists are ALWAYS LISTS.
type IssueReportsAnswer struct {
	// Enabled is the setting as this node applied it.
	Enabled bool `json:"enabled"`
	// Inert is why this build sends nothing whatever the setting says, "" for
	// one that may: `development`, `modified` or `no_commit`.
	Inert issuereport.InertReason `json:"inert"`
	// Relay is where a report goes, a constant of the build.
	Relay string `json:"relay"`
	// Reports is every defect the company has on record, sent or not.
	Reports  []issuereport.Row     `json:"reports"`
	Previews []issuereport.Preview `json:"previews"`
}

// issueReports answers `issue_reports`. A store it cannot read raises: "none
// found" and "could not read" are two facts.
func (s Sources) issueReports(ctx context.Context, _ Params) (any, error) {
	reports, err := s.IssueReports.List(ctx)
	if err != nil {
		return nil, err
	}
	previews, err := s.IssueReports.Previews(ctx)
	if err != nil {
		return nil, err
	}
	return IssueReportsAnswer{Enabled: s.IssueReports.Enabled(), Inert: s.IssueReports.Inert(), Relay: issuereport.RelayURL,
		Reports: reports, Previews: previews}, nil
}

// untoldDefects is every defect the engine found in itself that the project has not
// been told of. A node that keeps no record of them says nothing of them.
func (s Sources) untoldDefects(ctx context.Context) ([]issuereport.Defect, error) {
	if s.IssueReports == nil {
		return nil, errors.New("queries: this node keeps no record of the engine's own defects")
	}
	return s.IssueReports.Untold(ctx)
}
