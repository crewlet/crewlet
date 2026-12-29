// Package gather reads the atlas: it asks each place the engine already keeps
// what it knows, turns the answers into claims ([derive]) and folds them
// ([atlas.Fold]). Nothing here is stored and nothing is written; every answer
// says which sources it read, which it could not, and how many values it left
// out, so a partial read is never drawn as a whole one.
//
// Each source is a narrow interface defined here, the consumer, and a nil one
// is a source this node does not serve or this reader may not read. A source
// that fails is reported as unread and the rest of the atlas still answers:
// one slow store does not blank the map.
//
// Gitlet is read as the asker, never as the engine: a repository only its unit
// may read reaches only that unit. Only repositories the settings do not
// declare are read in detail, for their other hosts. The atlas's own log is one
// more source ([SourceLog]): what people recorded folds beside what is
// computed. A record source is the engine's own read as it stands, held by a
// compile-time assertion, so it cannot drift from the engine's answer. A
// connection test counts only against the server's current settings. An alarm
// joins its tool server or model entry by its kind, never its sentence.
//
// The decision is ADR-0126.
package gather

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/derive"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/statelog"
)

// GitletReads is Gitlet's read as the engine serves it to every surface
// (estate.CodeSeam satisfies it): the reader's own repositories, narrowed by
// Gitlet to what the reader may read.
type GitletReads interface {
	Read(ctx context.Context, q gitlet.ReadQuery) (gitlet.ReadAnswer, error)
}

// Log is the atlas's own log: what people told the engine (atlasdomain.Reader,
// or the estate router's reads of one).
type Log interface {
	Live(ctx context.Context, fresh statelog.Freshness) (atlasdomain.Live, error)
}

// Sources is where the atlas reads what the engine keeps, and what it was told.
// A nil source is one this node does not serve, or the reader may not read.
type Sources struct {
	Log          Log
	Gitlet       GitletReads
	Integrations IntegrationStates
	SeatAccess   SeatAccess
	Listings     Listings
	SignIns      SignIns
	Nodes        Nodes
	NodeStatuses NodeStatuses
	ServerTests  ServerTests
	AccessLog    AccessLog
	Usage        Usage
	Alarms       Alarms

	// Coordination is the topology of the broker the coordination sources
	// are read from, which sets how long a listing may take ([ListingBound]).
	// The zero value, solo, waits the longer term.
	Coordination jsprovision.Clustered
}

// Request is one read of the atlas.
type Request struct {
	// Company is the active company settings and Revision their revision;
	// they are read only through the redacting copy.
	Company  *config.Company
	Revision string
	// Deployment is the addresses the deployment answers at.
	Deployment derive.Deployment
	// Asker is who reads. Gitlet lists only the repositories they may read.
	Asker gitlet.Principal
	// GitletUnread is why Gitlet is not read for this asker ("" where it is):
	// said on its coverage only where the company hosts code there.
	GitletUnread string
	// Fresh is how fresh the replicated reads must be.
	Fresh statelog.Freshness
	// Now is the instant the atlas is read at: what the settings and records
	// say is seen at it, and the not-used-recently mark judged on it.
	Now time.Time
	// Clock is the atlas log's clock, read once for this read: an agent's
	// claim, stamped with the log's own instant, is aged on it alone
	// ([atlas.Fold]). Unread, no claim lapses or goes stale.
	Clock coord.LogReading
}

// SourceName names one place the atlas reads.
type SourceName string

// The places the atlas reads.
const (
	SourceSettings     SourceName = "settings"
	SourceLog          SourceName = "log"
	SourceGitlet       SourceName = "gitlet"
	SourceIntegrations SourceName = "integrations"
	SourceSeatAccess   SourceName = "seat_access"
	SourceToolServers  SourceName = "tool_servers"
	SourceNodes        SourceName = "nodes"
	SourceServerTests  SourceName = "server_tests"
	SourceAccessLog    SourceName = "access_log"
	SourceUsage        SourceName = "usage"
	SourceAlarms       SourceName = "alarms"
)

// SourceNames is every place the atlas reads, in the order an answer's
// coverage lists them.
var SourceNames = []SourceName{
	SourceAccessLog, SourceAlarms, SourceGitlet, SourceIntegrations, SourceLog, SourceNodes,
	SourceSeatAccess, SourceServerTests, SourceSettings, SourceToolServers, SourceUsage,
}

// recordsOf is the record families each source's read is turned into CLAIMS
// from. A source with none here states no fact: what it answers is joined to
// the view as health, holders and use. The nodes' presence also decides which
// tool server listings count, and a read of the nodes that failed reports the
// tool servers as unread itself.
var recordsOf = map[SourceName][]atlas.Record{
	SourceGitlet:       {atlas.RecordGitlet},
	SourceIntegrations: {atlas.RecordIntegrations},
	SourceToolServers:  {atlas.RecordToolServers},
	SourceNodes:        {atlas.RecordFleet},
}

// Claims reports whether the source can state a fact of the entry ref names,
// whether or not this read reached it: the settings and what people recorded
// of any entry, a record source of the entries its families name
// ([atlas.Record.Claims]), and a source that only joins health and use of
// none.
//
// A WRITE IS DECIDED ON THE SOURCES THIS ANSWERS TRUE FOR, never on every
// source: one that could not be read and says nothing of the entries a change
// touches holds nothing the change could collide with.
func (n SourceName) Claims(ref atlas.Ref) bool {
	if n == SourceSettings || n == SourceLog {
		return true
	}
	return slices.ContainsFunc(recordsOf[n], func(r atlas.Record) bool { return r.Claims(ref) })
}

// StatesFacts reports whether the source can state a fact of any entry at
// all, for a decision made over the whole view rather than about named
// entries.
func (n SourceName) StatesFacts() bool {
	return n == SourceSettings || n == SourceLog || len(recordsOf[n]) > 0
}

// Coverage is one source's part in a read: whether it was read in full, and
// why not where it was not.
type Coverage struct {
	Source   SourceName `json:"source"`
	Complete bool       `json:"complete"`
	Reason   string     `json:"reason,omitempty"`
}

// Answer is one read of the atlas.
type Answer struct {
	View     atlas.View        `json:"view"`
	Revision string            `json:"revision"`
	Coverage []Coverage        `json:"coverage"`
	Withheld []derive.Withheld `json:"withheld,omitempty"`

	// VendorApps is each vendor that is an installed module's
	// ([derive.Settings.VendorApps]). Not sent as it is: a reader is shown the
	// logo, never how the settings pin the package.
	VendorApps map[atlas.Vendor]derive.App `json:"-"`

	// Connections is each connection to one, by the name its claims are in
	// ([derive.Settings.Connections]).
	Connections map[string]derive.Connection `json:"connections"`

	// Recorded is every live claim the log answered, folded into View, for a
	// caller that decides on one the view does not show (a person's "not the
	// same"), and RecordedAt where that answer is current through. Never
	// sent anywhere: the view is the answer.
	Recorded   []atlas.Claim     `json:"-"`
	RecordedAt statelog.Position `json:"-"`
	// Clock is the request's reading of the atlas log's clock, the one View
	// was folded on, for a caller that ages a recorded claim beside it.
	Clock coord.LogReading `json:"-"`
}

// Complete reports whether name was read in full.
func (a Answer) Complete(name SourceName) bool {
	i := slices.IndexFunc(a.Coverage, func(c Coverage) bool { return c.Source == name })
	return i >= 0 && a.Coverage[i].Complete
}

// hostsCode reports whether the company keeps its repositories in Gitlet. One
// that does not has nothing there to read, so no reader misses anything of it.
func hostsCode(c *config.Company) bool {
	return c != nil && c.CodeBackendFor() == config.CodeGitlet
}

// ErrNoSource is a source this node does not serve or the reader may not read.
var ErrNoSource = errors.New("not served here, or not readable by this reader")

// Read reads the atlas.
func Read(ctx context.Context, src Sources, req Request) Answer {
	settings := derive.FromSettings(req.Company, req.Revision, req.Deployment)
	var derived []derive.Derived
	answer := Answer{Revision: req.Revision, Clock: req.Clock, VendorApps: settings.VendorApps(),
		Connections: settings.Connections()}
	take := func(d derive.Derived) {
		derived = append(derived, d)
		answer.Withheld = append(answer.Withheld, d.Withheld...)
	}
	take(settings.Claims(req.Now))
	answer.Coverage = append(answer.Coverage, Coverage{Source: SourceSettings, Complete: true})

	repos, checks, gitletCovered := readGitlet(ctx, src.Gitlet, settings, req)
	take(settings.Gitlet(repos, checks, req.Now))
	answer.Coverage = append(answer.Coverage, gitletCovered)

	pushes := make([]derive.RepoPush, 0, len(repos))
	for _, r := range repos {
		pushes = append(pushes, derive.RepoPush{Repo: r.Name, Last: r.LastPush})
	}
	// PUSHES ARE KNOWN ONLY FROM A LISTING READ IN FULL: a company hosting no
	// code in Gitlet has a complete read with nothing in it, and no push use.
	// THE LOG BESIDE THE RECORDS, among the same estate reads: it waits on
	// none of them, and a read's bound is counted in waves of them.
	reads := newStoreReads(src.Coordination)
	var (
		told   atlasdomain.Live
		logErr = ErrNoSource
	)
	if src.Log != nil {
		reads.estateRead(ctx, &logErr, func(ctx context.Context) (err error) {
			told, err = src.Log.Live(ctx, req.Fresh)
			return err
		})
	}
	records, covered := readRecords(ctx, reads, src, settings, req, pushes, gitletCovered.Complete && hostsCode(req.Company))
	answer.Coverage = append(answer.Coverage, covered...)
	recorded, joined := settings.Records(records, req.Now)
	take(recorded)

	if logErr != nil {
		told = atlasdomain.Live{}
	}
	answer.Recorded, answer.RecordedAt = told.Claims, told.Position
	answer.Coverage = append(answer.Coverage, logCoverage(told, logErr))

	total := 0
	for _, d := range derived {
		total += len(d.Claims)
	}
	claims := make([]atlas.Claim, 0, total+len(told.Claims))
	for _, d := range derived {
		claims = append(claims, d.Claims...)
	}
	claims = append(claims, told.Claims...)
	answer.View = atlas.Join(atlas.Fold(claims, req.Clock), joined, req.Now)
	slices.SortFunc(answer.Coverage, func(a, b Coverage) int { return cmp.Compare(a.Source, b.Source) })
	return answer
}

// logCoverage says how the read of every live claim the atlas's log holds
// went. A log this node cannot answer from, or holding a record this build
// cannot decode, is reported as read in part, and its claims still fold.
func logCoverage(live atlasdomain.Live, err error) Coverage {
	cov := Coverage{Source: SourceLog}
	switch {
	case errors.Is(err, ErrNoSource):
		cov.Reason = err.Error()
	case err != nil:
		cov.Reason = fmt.Sprintf("reading what people recorded: %v", err)
	case !live.Complete:
		cov.Reason = "this node holds a record of the atlas's log a newer build wrote, which it cannot read yet"
	default:
		cov.Complete = true
	}
	return cov
}

// readGitlet lists every repository the asker may read, the other hosts of
// those the settings do not declare, and the checks each default branch runs
// at its head. A repository whose detail or checks cannot be read is still
// listed, and the read says it is partial.
func readGitlet(ctx context.Context, reads GitletReads, s derive.Settings, req Request) (
	[]derive.GitletRepo, []derive.GitletCheck, Coverage) {
	cov := Coverage{Source: SourceGitlet}
	switch {
	case !hostsCode(req.Company):
		cov.Complete = true
		return nil, nil, cov
	case req.GitletUnread != "":
		cov.Reason = req.GitletUnread
		return nil, nil, cov
	case reads == nil:
		cov.Reason = ErrNoSource.Error()
		return nil, nil, cov
	}
	var summaries []gitlet.RepoSummary
	for cursor := ""; ; {
		page, err := reads.Read(ctx, gitlet.ReadQuery{Kind: gitlet.ReadRepos, Asker: req.Asker, Fresh: req.Fresh,
			Cursor: cursor, Limit: gitlet.MaxReposPerPage})
		if err != nil {
			cov.Reason = fmt.Sprintf("listing repositories: %v", err)
			return nil, nil, cov
		}
		summaries = append(summaries, page.Repos...)
		if cursor = page.Next; cursor == "" {
			break
		}
	}
	var repos []derive.GitletRepo
	var checks []derive.GitletCheck
	var failed []error
	for _, r := range summaries {
		repo := derive.GitletRepo{Name: r.Name, Status: string(r.Status), DefaultBranch: r.DefaultBranch,
			Visibility: string(r.Visibility), OwnerKind: string(r.Owner.Kind), Owner: r.Owner.Ref,
			LastPush: r.LastPushAt}
		if !s.Declares(r.Name) {
			if err := remotes(ctx, reads, req, &repo); err != nil {
				failed = append(failed, fmt.Errorf("the other hosts of %s: %w", r.Name, err))
			}
		}
		repos = append(repos, repo)
		if r.Head == "" || r.DefaultBranch == "" {
			continue
		}
		found, err := headChecks(ctx, reads, req, r)
		if err != nil {
			failed = append(failed, fmt.Errorf("the checks of %s: %w", r.Name, err))
			continue
		}
		checks = append(checks, found...)
	}
	cov.Complete = len(failed) == 0
	if len(failed) > 0 {
		cov.Reason = errors.Join(failed...).Error()
	}
	return repos, checks, cov
}

// remotes fills a repository's other hosts from its detail. The credential
// beside each is a reference the domain holds, and is never read.
func remotes(ctx context.Context, reads GitletReads, req Request, repo *derive.GitletRepo) error {
	a, err := reads.Read(ctx, gitlet.ReadQuery{Kind: gitlet.ReadRepo, Asker: req.Asker, Fresh: req.Fresh, Repo: repo.Name})
	if err != nil {
		return err
	}
	if a.Repo == nil {
		return nil
	}
	if m := a.Repo.Remotes.MirrorFrom; m != nil {
		repo.MirrorFrom = m.URL
	}
	if m := a.Repo.Remotes.MirrorTo; m != nil {
		repo.MirrorTo = m.URL
	}
	if i := a.Repo.Remotes.Import; i != nil {
		repo.ImportedFrom = i.Source.URL
	}
	return nil
}

// headChecks is each check's latest attempt on the default branch's head.
func headChecks(ctx context.Context, reads GitletReads, req Request, r gitlet.RepoSummary) ([]derive.GitletCheck, error) {
	a, err := reads.Read(ctx, gitlet.ReadQuery{Kind: gitlet.ReadChecks, Asker: req.Asker, Fresh: req.Fresh, Repo: r.Name,
		Checks: &gitlet.CheckQuery{OID: r.Head, Target: "refs/heads/" + r.DefaultBranch, Latest: true}})
	if err != nil {
		return nil, err
	}
	out := make([]derive.GitletCheck, 0, len(a.Checks))
	for _, c := range a.Checks {
		out = append(out, derive.GitletCheck{Repo: r.Name, Name: c.Name, State: string(c.State),
			Required: c.Required, External: c.Reporter != ""})
	}
	return out, nil
}
