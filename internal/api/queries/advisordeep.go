package queries

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/worklet"
)

// WHAT THE ADVISOR'S DEEP RUN MAY READ (ADR-0166): the engine's own read
// questions, the answers the dashboard reads, asked in process as the
// Advisor, from an allowlist. The registry checks each question's posture as
// it does for any caller, answers no credential or secret in clear, and has
// nothing that writes. Identity, sessions, credentials and conversations are
// not on the list.

// AskQuestion answers one registered question for the caller ctx carries.
type AskQuestion func(ctx context.Context, what string, p Params) (any, error)

// advisorReads is every question the deep run may ask, with its parameters
// and what it answers, in the order it lists them.
var advisorReads = []modelpass.Question{
	{Name: "advisor_snapshot", Params: "{range: 7d|14d|30d}", About: "the company's stats and chart series over the range, each stat beside the range before", Words: "the company's numbers"},
	{Name: "advisor_findings", Params: "{state: open|closed, severity, area, class, limit, cursor}", About: "the Advisor's findings as kept, with their facts and fixes", Words: "the findings"},
	{Name: "advisor_finding", Params: "{id}", About: "one finding with its history", Words: "one finding"},
	{Name: "advisor_run", Params: "{}", About: "the latest run: what each class concluded, and what it could not read", Words: "the last run"},
	{Name: "advisor_reports", Params: "{limit, cursor}", About: "the weekly reports' summaries", Words: "the weekly reports"},
	{Name: "advisor_report", Params: "{week}", About: "one week's report with its metrics", Words: "a weekly report"},
	{Name: "seat_activity", Params: "{seat, days, previous}", About: "every seat's turns over the days: started, by outcome, tokens", Words: "seat activity"},
	{Name: "tokens", Params: "{days, since, until, previous, seat}", About: "token spend by seat, model and day", Words: "token spend"},
	{Name: "schedules", Params: "{}", About: "every schedule with its cadence and its last fires; a row with count is that many skipped in a row since the time it names", Words: "the schedules"},
	{Name: "schedule_runs", Params: "{scope_type, scope_id, name, limit}", About: "one schedule's runs and what each did; a row with count is that many skipped in a row since the time it names", Words: "schedule runs"},
	{Name: "work_workload", Params: "{unit}", About: "who holds how much open work, by status", Words: "who holds open work"},
	{Name: "work_flow", Params: "{bucket, points, project}", About: "the company's work over time: created, started, done", Words: "the flow of work"},
	{Name: "work_items", Params: "{status_group: " + worklet.StatusGroupWords() + ", assignee: a seat's handle, type, limit, cursor}",
		About: "work items narrowed by status, assignee and type", Words: "work items"},
	{Name: "work_projects", Params: "{limit}", About: "the projects with their task counts", Words: "the projects"},
}

// AdvisorPrincipal is the Advisor as it asks the engine's questions and as it
// sends what it may do by itself: the engine itself, holding an
// administrator's reads, never a person's grant and never a credential
// presented over a socket. Of an administrator's writes it has those the
// authority table marks as the engine's alone (authz.AloneOf).
func AdvisorPrincipal() iam.Principal {
	return iam.Principal{ID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("crewlet/advisor")), Login: "engine:advisor",
		Kind: iam.KindEngine, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}
}

// advisorAsks is the questions it may ask answered through ask as the Advisor.
type advisorAsks struct {
	ask AskQuestion
	may []modelpass.Question
}

var _ modelpass.Reads = advisorAsks{}

func (r advisorAsks) Questions() []modelpass.Question { return r.may }

func (r advisorAsks) Answer(ctx context.Context, name string, params map[string]any) (any, error) {
	if r.ask == nil {
		return nil, errors.New("queries: this node asks no questions for the Advisor")
	}
	answer, err := r.ask(iam.WithPrincipal(ctx, AdvisorPrincipal()), name, FromMap(params))
	if errors.Is(err, ErrBadParams) {
		// A REFUSED READ SAYS ITS OWN SENTENCE, the one its step shows as why,
		// without the class's package text.
		return nil, errors.New(RefusalDetail(err))
	}
	return handedOver(answer), err
}

// handedOver is answer as the Advisor's model is given it: without who signed a model or a
// tool server in, the account it is signed in to, a sign-in under way, what an agent's
// held call would send, or who a program on a server runs as. The engine's own tools and
// each agent's go too: no tool server is told by them, and a large company's alone are
// past what one read takes.
func handedOver(answer any) any {
	switch a := answer.(type) {
	case MCPStatusAnswer:
		a.Approvals, a.EmailsWithheld, a.Builtin, a.Agents = []MCPApproval{}, "", []BuiltinGroup{}, []MCPAgentTools{}
		a.Servers = slices.Clone(a.Servers)
		for i := range a.Servers {
			if a.Servers[i].OAuth != nil {
				signedIn := *a.Servers[i].OAuth
				signedIn.ConnectedBy = nil
				a.Servers[i].OAuth = &signedIn
			}
		}
		return a
	case ModelEntriesAnswer:
		a.Entries = slices.Clone(a.Entries)
		for i := range a.Entries {
			e := &a.Entries[i]
			e.DeviceSignIn, e.SignIn.StoredBy = nil, nil
			e.SignIn.HostLogins = slices.Clone(e.SignIn.HostLogins)
			for j := range e.SignIn.HostLogins {
				e.SignIn.HostLogins[j].Account = nil
			}
		}
		return a
	case ModelCheck:
		a.By = ""
		return a
	case NodePrograms:
		a.Programs.Programs = slices.Clone(a.Programs.Programs)
		for i := range a.Programs.Programs {
			a.Programs.Programs[i].User = ""
		}
		return a
	}
	return answer
}

// advisorDeepData is what one deep run reads at now: what the daily pass
// reads, the company's snapshot over the week, and the allowlisted reads.
func (s Sources) advisorDeepData(ask AskQuestion) func(ctx context.Context, now time.Time) (modelpass.DeepData, error) {
	return func(ctx context.Context, now time.Time) (modelpass.DeepData, error) {
		d, err := s.advisorModelData(ctx, now)
		if err != nil {
			return modelpass.DeepData{}, err
		}
		return modelpass.DeepData{Data: d, Snapshot: s.AdvisorSnapshot(ctx, now, 7), Reads: advisorAsks{ask: ask, may: advisorReads}}, nil
	}
}

// advisorDeepBounds is a deep run's bounds as the company sets them.
func advisorDeepBounds(c *config.Company) modelpass.DeepBounds {
	b := modelpass.DefaultDeepBounds
	if c == nil {
		return b
	}
	if c.Advisor.Deep.Ceiling > 0 {
		b.Tokens = c.Advisor.Deep.Ceiling
	}
	if c.Advisor.Deep.Minutes > 0 {
		b.Minutes = c.Advisor.Deep.Minutes
	}
	return b
}
