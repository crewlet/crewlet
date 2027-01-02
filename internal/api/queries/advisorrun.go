package queries

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/notice"
)

// AdvisorModelSummary is what the latest run's model pass did.
type AdvisorModelSummary struct {
	Status  advisor.PassStatus   `json:"status"`
	Tokens  int                  `json:"tokens"`
	Listed  int                  `json:"listed"`
	Dropped map[advisor.Drop]int `json:"dropped"`
	// Repaired counts the findings listed after a repair (a fix not built,
	// words reworded by the model or said by the engine), by the repair.
	Repaired map[advisor.Repair]int `json:"repaired"`
	Reason   string                 `json:"reason"`
}

// RunRunning is the status of a Run no run has answered yet.
const RunRunning = "running"

// AdvisorRunSummary is one run as a person reads it.
type AdvisorRunSummary struct {
	RunID     string     `json:"run_id"`
	Trigger   string     `json:"trigger"`
	By        string     `json:"by"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	// Status is running, done, failed, ceiling or interrupted (a deep run
	// whose holder stopped during it, which concluded nothing).
	Status string `json:"status"`
	// ClassesRun is how many scopes the run concluded about, and Unread the
	// sources it could not read, by their words.
	ClassesRun int                  `json:"classes_run"`
	Unread     []string             `json:"unread"`
	Opened     int                  `json:"opened"`
	Resolved   int                  `json:"resolved"`
	Model      *AdvisorModelSummary `json:"model"`
	// Kind is "rules" for a run of the detectors (with the model pass where
	// one ran), "deep" for an investigation (ADR-0166).
	Kind string `json:"kind"`
	// Progress is a deep run's progress lines, oldest first; [] otherwise.
	Progress []AdvisorProgress `json:"progress"`
	// Budget is what a deep run spent of its bounds, as far as its record says it; nil otherwise.
	Budget *AdvisorRunBudget `json:"budget"`
	// StoppedBy is the bound a deep run stopped at, or "done"; nil otherwise.
	StoppedBy *string `json:"stopped_by"`
	// Agenda is how far a deep run is through the questions it has to
	// answer, in flight or ended; nil for a rules run, or one that kept none.
	Agenda *AdvisorAgenda `json:"agenda"`
	// Classes is what the run concluded about each class: found, clear,
	// silent (with why) or unread; [] for a run that ran no rules.
	Classes []AdvisorClassOutcome `json:"classes"`
	// DeepSkipped is why a press's deep part did not run: "kept" (an
	// investigation from DeepKeptFrom stands) or "no_model"; nil where it
	// ran, or for a run that has none.
	DeepSkipped  *string    `json:"deep_skipped"`
	DeepKeptFrom *time.Time `json:"deep_kept_from"`
}

// AdvisorProgress is one step of a deep run, as its progress line says it.
type AdvisorProgress struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	// Step is note, read, verdict, question or checks; a line written before
	// steps is a note.
	Step string `json:"step"`
	// State is done, failed or running: running only for the newest note,
	// read or checks of a run still in flight.
	State string `json:"state"`
	// Detail is what the step asked: a read's call, a verdict's item and
	// question; Why a failed step's reason. "" where none.
	Detail string `json:"detail"`
	Why    string `json:"why"`
}

// The states a step reads in.
const (
	StepDone    = "done"
	StepFailed  = "failed"
	StepRunning = "running"
)

// stepsOf is lines as a run's steps, oldest first. A failed read folds into
// the newest earlier read of the same call with no outcome yet, so each read
// is one step; running says the run is still in flight.
func stepsOf(lines []advisordomain.ProgressLine, running bool) []AdvisorProgress {
	out := make([]AdvisorProgress, 0, len(lines))
	// open is each read step begun with no outcome yet, by its index.
	open := map[int]bool{}
	for _, l := range lines {
		step := l.Step
		if step == "" {
			step = advisordomain.ProgressNote
		}
		p := AdvisorProgress{At: l.At, Text: l.Text, Step: string(step), State: StepDone, Detail: l.Detail, Why: l.Why}
		if l.Failed {
			p.State = StepFailed
		}
		if l.Failed && step == advisordomain.ProgressRead {
			began := -1
			for i := len(out) - 1; i >= 0; i-- {
				if open[i] && out[i].Detail == l.Detail {
					began = i
					break
				}
			}
			if began >= 0 {
				out[began], open[began] = p, false
				continue
			}
		}
		open[len(out)] = step == advisordomain.ProgressRead && !l.Failed
		out = append(out, p)
	}
	if last := len(out) - 1; running && last >= 0 && out[last].State == StepDone {
		switch advisordomain.ProgressStep(out[last].Step) {
		case advisordomain.ProgressNote, advisordomain.ProgressRead, advisordomain.ProgressChecks:
			out[last].State = StepRunning
		}
	}
	return out
}

// AdvisorAgenda is a deep run's questions, and how many it has answered.
type AdvisorAgenda struct {
	Items    int `json:"items"`
	Answered int `json:"answered"`
}

// agendaOf is items as a run's summary counts them.
func agendaOf(items []modelpass.AgendaItem) *AdvisorAgenda {
	if len(items) == 0 {
		return nil
	}
	out := &AdvisorAgenda{Items: len(items)}
	for _, it := range items {
		switch it.Verdict {
		case modelpass.VerdictConfirmed, modelpass.VerdictRefuted, modelpass.VerdictUnreadable:
			out.Answered++
		}
	}
	return out
}

// AdvisorRunBudget is what a deep run spent of its bounds.
type AdvisorRunBudget struct {
	Tokens         int64 `json:"tokens"`
	TokensCeiling  int64 `json:"tokens_ceiling"`
	Minutes        int64 `json:"minutes"`
	MinutesCeiling int64 `json:"minutes_ceiling"`
}

// AdvisorClassOutcome is what a run concluded about one class.
type AdvisorClassOutcome struct {
	Class  string          `json:"class"`
	Status advisor.Outcome `json:"status"`
	Reason *string         `json:"reason"`
}

// RunKindRules is a run of the detectors, the model pass beside them where one ran.
const RunKindRules = "rules"

// advisorRun answers `advisor_run`: the latest run, or a Run waiting for
// the duty's next tick, which reads as running.
func (s Sources) advisorRun(ctx context.Context, _ Params) (any, error) {
	run, err := s.latestRun(ctx)
	if err != nil || run == nil {
		return nil, err
	}
	return *run, nil
}

// latestRun is the run a person reads as the latest: a deep run in flight
// with its progress so far, a Run waiting for the duty's next tick, which
// reads as running, or the run that ended last; nil where none ran. A run
// heard from before the last run ended, or not for longer than a deep run
// lasts, is not in flight: its holder stopped, and the next one closes it.
func (s Sources) latestRun(ctx context.Context) (*AdvisorRunSummary, error) {
	live, lines, flying, err := s.Advisor.LiveProgress(ctx, advisorFresh)
	if err != nil {
		return nil, advisorUnreadable(err)
	}
	pending, err := s.Advisor.PendingRequests(ctx, advisorFresh)
	if err != nil {
		return nil, advisorUnreadable(err)
	}
	// HOW FAR IT IS, from the checkpoint it keeps as it answers its agenda.
	var agenda *AdvisorAgenda
	if flying {
		body, found, cerr := s.Advisor.Checkpoint(ctx, live, advisorFresh)
		if cerr != nil {
			return nil, advisorUnreadable(cerr)
		}
		var kept modelpass.Checkpoint
		if found && json.Unmarshal(body, &kept) == nil {
			agenda = agendaOf(kept.Agenda)
		}
	}
	progress := func(out *AdvisorRunSummary) *AdvisorRunSummary {
		if flying && out.RunID == live {
			out.Kind = string(advisordomain.RunKindDeep)
			out.Agenda = agenda
			out.Progress = stepsOf(lines, true)
		}
		return out
	}
	if len(pending) > 0 {
		p := pending[0]
		return progress(&AdvisorRunSummary{RunID: p.ID, Trigger: string(advisordomain.TriggerPerson), By: p.By,
			StartedAt: p.RequestedAt, Status: RunRunning, Unread: []string{}, Kind: string(p.Kind.OrRules()),
			Progress: []AdvisorProgress{}, Classes: []AdvisorClassOutcome{}}), nil
	}
	row, found, err := s.Advisor.LatestRun(ctx, advisorFresh)
	if err != nil {
		return nil, advisorUnreadable(err)
	}
	if flying && len(lines) > 0 && deepHeard(lines[len(lines)-1].LoggedAt, row, found, s.FleetTime) {
		// A DEEP RUN AT ITS SLOT, which nobody asked for: its first line
		// is as early as the log says it began.
		return progress(&AdvisorRunSummary{RunID: live, Trigger: string(advisordomain.TriggerSchedule),
			StartedAt: lines[0].At, Status: RunRunning, Unread: []string{}, Progress: []AdvisorProgress{},
			Classes: []AdvisorClassOutcome{}}), nil
	}
	if !found {
		return nil, nil
	}
	out, err := runSummary(row)
	if err != nil || row.Kind != advisordomain.RunKindDeep {
		return out, err
	}
	// A FINISHED RUN'S WHOLE TRAIL is on its progress record, kept with the
	// run: every read it asked and the verdict on each agenda item. Its own
	// record keeps only its last lines, which stand where the record holds
	// no line (a run older than its lines' retention).
	trail, err := s.Advisor.RunProgress(ctx, row.ID, advisorFresh)
	if err != nil {
		return nil, advisorUnreadable(err)
	}
	if len(trail) > 0 {
		out.Progress = stepsOf(trail, false)
	}
	return out, nil
}

// deepHeard reports whether a deep run whose newest line the log took at heard
// is still in flight: heard no earlier than the latest run's record, both the
// log's stamps, and within [duty.DeepLongest] of the fleet's time, one pinned
// reading, so off by at most WindowClockErr and the log leaders'
// disagreement (ADR-0203). A stamp an older data node's answer lacks cuts
// nothing: a line with none reads as heard longest ago, never in flight, and
// no record with none ends one.
func deepHeard(heard time.Time, latest advisordomain.RunRow, found bool, fleet fleettime.Clock) bool {
	if found && !latest.RecordedAt.IsZero() && heard.Before(latest.RecordedAt) {
		return false
	}
	return advisor.FleetReading(fleet).DeadlinesPassedBy().Sub(heard) < duty.DeepLongest
}

// runSummary is row as a person reads it.
func runSummary(row advisordomain.RunRow) (*AdvisorRunSummary, error) {
	out := &AdvisorRunSummary{RunID: row.ID, Trigger: string(row.Trigger), By: row.By, StartedAt: row.StartedAt,
		EndedAt: instant(row.EndedAt), Status: string(row.Status), Unread: []string{}, Kind: RunKindRules,
		Progress: []AdvisorProgress{}, Classes: []AdvisorClassOutcome{}}
	var scopes []duty.ScopeRecord
	if len(row.Classes) > 0 {
		if err := json.Unmarshal(row.Classes, &scopes); err != nil {
			return nil, fmt.Errorf("queries: run %s's classes do not decode: %w", row.ID, err)
		}
	}
	for _, s := range scopes {
		if s.Outcome != "" {
			// A CLASS'S LINE, not a scope's: what the run concluded about it.
			c := AdvisorClassOutcome{Class: s.Class, Status: s.Outcome}
			if s.Reason != "" {
				c.Reason = &s.Reason
			}
			out.Classes = append(out.Classes, c)
			continue
		}
		out.Opened += s.Opened
		out.Resolved += s.Resolved
		switch s.Status {
		case advisordomain.ClassDone:
			if !duty.MarksAPass(s.Class) {
				out.ClassesRun++
			}
		case advisordomain.ClassUnread:
			if _, word, ok := strings.Cut(s.Class, "/"); ok && !slices.Contains(out.Unread, word) {
				out.Unread = append(out.Unread, word)
			}
		}
	}
	out.Kind = string(row.Kind.OrRules())
	if len(row.Model) > 0 && string(row.Model) != "null" {
		// A DEEP RUN'S RECORD is a pass with its progress, bounds and stop.
		var pass modelpass.DeepRun
		if err := json.Unmarshal(row.Model, &pass); err != nil {
			return nil, fmt.Errorf("queries: run %s's model pass does not decode: %w", row.ID, err)
		}
		tokens := pass.InputTokens + pass.OutputTokens + pass.TokensBefore
		out.Model = &AdvisorModelSummary{Status: pass.Status, Tokens: tokens,
			Listed: pass.Listed, Dropped: nonNilMap(pass.Dropped), Repaired: nonNilMap(pass.Repaired),
			Reason: pass.Reason}
		if row.Kind == advisordomain.RunKindDeep {
			kept := make([]advisordomain.ProgressLine, 0, len(pass.Progress))
			for _, p := range pass.Progress {
				kept = append(kept, advisordomain.ProgressLine{At: p.At, Text: p.Text, Step: p.Step,
					Failed: p.Failed, Detail: p.Detail, Why: p.Why})
			}
			out.Progress = stepsOf(kept, false)
			// A DEEP PART THAT DID NOT RUN spent nothing of bounds it never
			// had, and one that never began, or stopped before its first
			// checkpoint, says no bounds either.
			switch {
			case pass.Skipped != "":
				out.DeepSkipped, out.DeepKeptFrom = &pass.Skipped, pass.KeptFrom
			case pass.Bounds != (modelpass.DeepBounds{}):
				out.Budget = &AdvisorRunBudget{Tokens: int64(tokens), TokensCeiling: int64(pass.Bounds.Tokens),
					Minutes: int64(math.Ceil(pass.Minutes)), MinutesCeiling: int64(pass.Bounds.Minutes)}
			}
			if pass.StoppedBy != "" {
				out.StoppedBy = &pass.StoppedBy
			}
			if t := pass.Tally; t != nil && t.Items > 0 {
				out.Agenda = &AdvisorAgenda{Items: t.Items, Answered: t.Items - t.Open}
			}
		}
	}
	return out, nil
}

func nonNilMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return map[K]V{}
	}
	return m
}

// UnreadFindings is the unread word of a node that could not read the advisor
// log itself, so the notices of its blocking findings could not be said.
const UnreadFindings = "findings"

// UnreadClocks is the unread word of a node that could not read the fleet's
// status records, so which nodes' clocks an app refuses could not be said.
const UnreadClocks = "clocks"

// UnreadOAuthGrants is the unread word of a node that could not read the
// company's OAuth grants, so which registered clients a moved address left
// behind could not be said.
const UnreadOAuthGrants = "oauth_grants"

// UnreadEmails is the unread word of a node that could not read the company's
// emails, so whether an email budget is used up could not be said.
const UnreadEmails = "emails"

// UnreadNodeJoins is the unread word of a node that could not read the servers
// that join, so whether one waits for somebody to let it in could not be said.
const UnreadNodeJoins = "node_joins"

// OAuthClientReader reads the OAuth clients a person registered at their
// vendors, each with the redirect its last grant came back through, and the
// callback a sign-in comes back to now, "" with no public address.
type OAuthClientReader interface {
	RegisteredClients(ctx context.Context) ([]notice.RegisteredClient, error)
	CallbackURL() string
}

// redirectNotices is the notice of the OAuth clients a person registered whose
// last sign-in came back to another address than this node's callback now
// ([notice.FromRedirects]); false where the grants cannot be read.
func (s Sources) redirectNotices(ctx context.Context) ([]notice.Notice, bool) {
	if s.OAuthClients == nil {
		return nil, true
	}
	clients, err := s.OAuthClients.RegisteredClients(ctx)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_oauth_grants_unread", "error", err.Error())
		return nil, false
	}
	return notice.FromRedirects(s.OAuthClients.CallbackURL(), clients), true
}

// joinNotices is the notice of every server that waits for somebody to let it in
// ([notice.FromNodeJoins]); false where the joins cannot be read.
func (s Sources) joinNotices(ctx context.Context) ([]notice.Notice, bool) {
	if s.NodeJoins == nil {
		return nil, true
	}
	waiting, err := s.NodeJoins.Waiting(ctx)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_node_joins_unread", "error", err.Error())
		return nil, false
	}
	servers := make([]notice.WaitingServer, len(waiting))
	for i, is := range waiting {
		servers[i] = notice.WaitingServer{Join: is.ID, Characters: is.Characters}
		if is.Machine != nil {
			servers[i].Name = is.Machine.Name
		}
		if is.AskedAt != nil {
			servers[i].Since = *is.AskedAt
		}
	}
	return notice.FromNodeJoins(servers), true
}

// clockNotices is the notice of every live node's clock that a connected app refuses,
// off the nodes' status records; false where those cannot be read.
func (s Sources) clockNotices(ctx context.Context) ([]notice.Notice, bool) {
	if s.Coord == nil || s.NodeStatuses == nil {
		return nil, true
	}
	_, records, err := s.liveStatuses(ctx, coord.NodeStatusRead{Clock: true})
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_clocks_unread", "error", err.Error())
		return nil, false
	}
	var clocks []notice.RefusedClock
	for _, node := range slices.Sorted(maps.Keys(records)) {
		r := records[node]
		if r.Clock == nil {
			continue
		}
		// A connection that is gone since refuses nothing.
		if app, on := s.connectedApp(r.Clock.Connection); on {
			clocks = append(clocks, notice.RefusedClock{Node: node, App: app, RefusedClock: *r.Clock})
		}
	}
	return notice.FromClocks(clocks), true
}

// connectedApp is what people read for a connection to an installed module, false where the
// running company has none of that name.
func (s Sources) connectedApp(connection string) (string, bool) {
	if s.Company == nil {
		return "", false
	}
	company, _ := s.Company()
	d, on := company.Connected(connection)
	if !on {
		return "", false
	}
	return module.ConnectionName(d.Title, company.ConnectionOf(connection), connection), true
}

// moduleNotices is the notices of what the company's installed modules call that their
// vendors take away: one for each module or product it is connected to, on the page of the
// first connection.
func (s Sources) moduleNotices(now time.Time) []notice.Notice {
	if s.Company == nil {
		return nil
	}
	company, _ := s.Company()
	var all []notice.ModuleRetirement
	seen := map[module.Ref]bool{}
	for _, name := range company.Connections() {
		of := company.ConnectionOf(name)
		d, read := company.Connected(name)
		if !read || seen[of] {
			continue
		}
		seen[of] = true
		if r, retires := d.Retiring(); retires {
			all = append(all, notice.ModuleRetirement{Connection: name, Module: d.Module().Title, What: r.What, Day: r.Day})
		}
	}
	return notice.FromModules(all, now)
}

// emailNotices is the notice of each email budget with nothing left, for everybody or for a share of
// those who write alone; false where the company's emails cannot be read.
func (s Sources) emailNotices(ctx context.Context) ([]notice.Notice, bool) {
	if s.Email == nil {
		return nil, true
	}
	budgets, err := s.Email.EmailBudgets(ctx)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_email_budgets_unread", "error", err.Error())
		return nil, false
	}
	var spent []notice.SpentEmail
	for _, b := range budgets {
		of := notice.SpentEmail{Agent: b.Agent, Received: b.Counts == book.CounterReceived, Period: b.Period,
			Ends: b.ResetsAt, Limit: b.Limit, Setting: b.Setting}
		// THE LARGEST THAT IS USED UP SAYS IT, since nobody in a smaller one gets in then either.
		i := slices.IndexFunc(b.Shares, func(its engine.EmailShare) bool { return its.State == types.BudgetRefusing })
		switch {
		case b.State == types.BudgetRefusing:
		case i >= 0:
			of.Share, of.Part = b.Shares[i].Of, b.Shares[i].Limit
		default:
			continue
		}
		spent = append(spent, of)
	}
	return notice.FromEmailBudgets(spent), true
}

// AdvisorNotices is `advisor_notices`: the platform notices the Advisor's
// blocking findings, the fleet's alarms and the held conversations raise
// (ADR-0116), and what the latest run could not read.
type AdvisorNotices struct {
	Notices []notice.Notice `json:"notices"`
	Unread  []string        `json:"unread"`
}

// advisorNotices answers `advisor_notices`.
func (s Sources) advisorNotices(ctx context.Context, _ Params) (any, error) {
	answer, _ := s.platformNotices(ctx)
	return answer, nil
}

// platformNotices reads what `advisor_notices` answers. A SOURCE THAT FAILS IS
// NAMED, never the whole answer lost: an alarm is said whether or not the
// advisor log could be read.
//
// whole is false where one of those reads failed, so that a notice may stand
// unsaid. What the Advisor's latest run could not read is named beside them and
// hides none: a finding stands until a run that did read its source closes it.
func (s Sources) platformNotices(ctx context.Context) (out AdvisorNotices, whole bool) {
	now := s.clock()
	alarms, alarmsKnown := s.noticedAlarms(ctx)
	held, heldKnown := s.heldConversations(ctx)
	out.Unread = []string{}
	var listed []notice.Listed
	rows, err := s.Advisor.NonClosed(ctx, advisorFresh)
	if err == nil {
		listed, err = noticeable(rows, now)
	}
	if err == nil {
		var run *AdvisorRunSummary
		if run, err = s.latestRun(ctx); err == nil && run != nil {
			out.Unread = append(out.Unread, run.Unread...)
		}
	}
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_findings_unread", "error", err.Error())
		out.Unread = append(out.Unread, UnreadFindings)
	}
	if !alarmsKnown && !slices.Contains(out.Unread, advisor.UnreadFleetAlarms) {
		out.Unread = append(out.Unread, advisor.UnreadFleetAlarms)
	}
	if !heldKnown {
		out.Unread = append(out.Unread, advisor.UnreadHolds)
	}
	findings := make([]advisor.Finding, 0, len(listed))
	for _, l := range listed {
		findings = append(findings, l.Finding)
	}
	vendors, clocksKnown := s.clockNotices(ctx)
	vendors = append(vendors, s.moduleNotices(now)...)
	if !clocksKnown {
		out.Unread = append(out.Unread, UnreadClocks)
	}
	redirects, redirectsKnown := s.redirectNotices(ctx)
	if !redirectsKnown {
		out.Unread = append(out.Unread, UnreadOAuthGrants)
	}
	emails, emailsKnown := s.emailNotices(ctx)
	if !emailsKnown {
		out.Unread = append(out.Unread, UnreadEmails)
	}
	joins, joinsKnown := s.joinNotices(ctx)
	if !joinsKnown {
		out.Unread = append(out.Unread, UnreadNodeJoins)
	}
	out.Notices = notice.WithFindings(notice.Read(findings, alarms, held, vendors, redirects, emails, joins, now), listed)
	return out, err == nil && alarmsKnown && heldKnown && clocksKnown && redirectsKnown && emailsKnown && joinsKnown
}

// noticeable is every live finding a notice may be raised for: open, and
// neither snoozed at now nor applied and waiting on its effect.
func noticeable(rows []advisordomain.FindingRow, now time.Time) ([]notice.Listed, error) {
	var out []notice.Listed
	for _, r := range rows {
		//fleettime:local a snooze only shapes what a person is told
		if advisor.State(r.State) != advisor.StateOpen || r.SnoozedUntil.After(now) {
			continue
		}
		var o advisor.Observation
		if err := json.Unmarshal(r.Body, &o); err != nil {
			return nil, fmt.Errorf("queries: finding %s does not decode: %w", r.ID, err)
		}
		out = append(out, notice.Listed{ID: r.ID, Finding: o.Finding})
	}
	return out, nil
}
