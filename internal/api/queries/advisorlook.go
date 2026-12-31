package queries

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A LOOK INTO A FINDING READS: what the Advisor's investigation may
// (advisordeep.go), and what says how the engine itself is, since most of what
// the rules have no fix for is about its servers. Still nothing of anybody's
// identity, sessions, credentials or conversations.

// lookReads is every question a look may ask, in the order it lists them.
var lookReads = slices.Concat([]modelpass.Question{
	{Name: "engine_errors", Params: "{}", About: "each error the servers logged in the last hour, by name: how often, since when, on which servers, what each said last, and the alarm that explains it", Words: "the engine's errors"},
	{Name: "changes", Params: "{since, until: RFC 3339}", About: "what changed in the window, newest first: the company's configuration, what all servers share one setting of, the key they encrypt under, a server's own file, its release or a harness's, and each start of a server", Words: "what changed"},
	{Name: "fleet", Params: "{}", About: "every server as it says it is: its release, its parts, what it does, and each alarm it has with its reading", Words: "the servers"},
	{Name: "fleet_broker", Params: "{}", About: "what each server says of the message broker it is part of, and where they disagree", Words: "the message broker"},
	{Name: "mcp_servers_status", Params: "{}", About: "every tool server the agents use: how many of its instances serve, are down or wait on each server of the fleet, since when, what each said last, how it is signed in, and each alarm it has", Words: "the tool servers"},
	{Name: "llm_entries", Params: "{}", About: "every model the company runs on: how it signs in, what refused it last, the limit it sits out and until when, the agents waiting for it, and each alarm it has", Words: "the models"},
	{Name: "llm_check", Params: "{key: a model's key}", About: "what the last check of one model found, step by step", Words: "a model's last check"},
	{Name: "machine_histories", Params: "{}", About: "which servers have a history of their machine, a server that is gone included", Words: "the servers' machines"},
	{Name: "machine_history", Params: "{node, window: " + words.Or(advisordomain.MachineWindows) + ", until: RFC 3339}", About: "what one server's machine did over the window: processor, memory, disk and network", Words: "a server's machine"},
	{Name: "node_log", Params: "{node, since, until: RFC 3339, level: " + words.Or(nodelog.Levels) + ", q: words each line holds, limit}", About: "what one server logged in the window, the last hour by default: how many lines have each name, and of the newest when each was logged, what it failed with and what the engine makes of that", Words: "a server's log"},
	{Name: "node_programs", Params: "{node}", About: "what runs on one server's machine, watched for two seconds: how much processor and memory each program takes, what it reads and writes, whether it waits for a disk, and whose it is, an agent's among them", Words: "a server's programs"},
	{Name: "node_profile", Params: "{node}", About: "what one server's engine is busy with, watched for five seconds: where in Crewlet's code its processor time and its memory go, which goroutines wait and for what, and what held the locks they waited for", Words: "what a server's engine does"},
	{Name: "config_entities", Params: "{kind: " + words.Or(configapi.EntityKinds()) + ", id}", About: "one kind of the company's configuration: the ids it has, or the one named as it is set", Words: "the company's configuration"},
	{Name: "config_diff", Params: "{revision_id}", About: "how one revision of the company's configuration differs from the active one", Words: "a change to the company's configuration"},
}, advisorReads)

// firstLookReads are the reads the engine asks before a look's first round: the errors, what
// changed in the day before the first of its findings opened until the last did, and how the
// servers, the tool servers and the models stand where one of them is about those.
func firstLookReads(findings []advisor.Lookable) []modelpass.FirstRead {
	opened := func(f advisor.Lookable) time.Time { return f.Since }
	byOpening := slices.SortedFunc(slices.Values(findings), func(a, b advisor.Lookable) int {
		return opened(a).Compare(opened(b)) //fleettime:local both are the log's own instants, set in order on its one clock
	})
	if len(byOpening) == 0 {
		return nil
	}
	first := []modelpass.FirstRead{{Name: "engine_errors"}, {Name: "changes", Params: map[string]any{
		"since": opened(byOpening[0]).Add(-changesSpan).UTC().Format(time.RFC3339),
		"until": opened(byOpening[len(byOpening)-1]).UTC().Format(time.RFC3339)}}}
	for _, r := range lookStates {
		if slices.ContainsFunc(findings, r.of) {
			first = append(first, modelpass.FirstRead{Name: r.read})
		}
	}
	return first
}

// lookStates is the read that says how a finding's subject stands now, by what it is about.
var lookStates = []struct {
	of   func(advisor.Lookable) bool
	read string
}{
	{func(f advisor.Lookable) bool {
		return f.Subject.Kind == advisor.SubjectAlarm || f.Subject.Kind == advisor.SubjectNode ||
			f.Class == advisor.ClassEngineError
	}, "fleet"},
	{func(f advisor.Lookable) bool { return f.Subject.Kind == advisor.SubjectToolServer }, "mcp_servers_status"},
	{func(f advisor.Lookable) bool { return f.Subject.Kind == advisor.SubjectModel }, "llm_entries"},
}

// advisorLookData is what one look is given: the company it is charged to, the allowlisted
// reads, the first of them, the engine's documentation and source, and, where the company
// lets it, what it may do by itself.
func (s Sources) advisorLookData(ask AskQuestion, acts modelpass.Acts) func(ctx context.Context, now time.Time,
	findings []advisor.Lookable) (modelpass.LookData, error) {

	return func(ctx context.Context, _ time.Time, findings []advisor.Lookable) (modelpass.LookData, error) {
		company, _, err := s.Config.FleetCompany(ctx)
		if err != nil {
			return modelpass.LookData{}, err
		}
		if company == nil {
			return modelpass.LookData{}, errNoCompanyYet
		}
		d := modelpass.LookData{Company: company, Servers: s.lookServers(ctx, findings), Findings: findings,
			Docs: s.EngineDocs, Source: s.EngineSource, Reads: advisorAsks{ask: ask, may: lookReads},
			First: firstLookReads(findings)}
		if company.Advisor.MayActAlone() {
			d.Acts = acts
		}
		return d, nil
	}
}

// lookServers is each server a look may name: the live ones, and those its findings are about,
// which may be gone. A look goes on without the live ones where they cannot be read, since
// that may be what it looks into.
func (s Sources) lookServers(ctx context.Context, findings []advisor.Lookable) []string {
	ids := []string{}
	for _, f := range findings {
		if f.Subject.Kind == advisor.SubjectNode {
			ids = append(ids, f.Subject.Name)
		}
	}
	if s.Coord == nil {
		return ids
	}
	leases, err := s.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_look_servers_unread", "error", err.Error())
	}
	for _, lease := range leases {
		if id := nameIn(coord.ClassNode, lease.Resource); !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// The parts of an investigation's bounds a look has, and its rounds: it reads for a few
// findings what an investigation reads for all. No smaller than the least an investigation
// may be given, below which a run ends before it has read enough to answer.
const (
	lookTokensShare  = 4
	lookMinutesShare = 2
	minLookMinutes   = 5
	lookRounds       = 40
)

// advisorLookBounds is a look's bounds, by the investigation's as the company sets them.
func advisorLookBounds(c *config.Company) modelpass.DeepBounds {
	b := advisorDeepBounds(c)
	return modelpass.DeepBounds{Tokens: max(b.Tokens/lookTokensShare, config.MinAdvisorDeepTokens),
		Minutes: max(b.Minutes/lookMinutesShare, minLookMinutes), Rounds: lookRounds}
}

// AdvisorLook is what the Advisor's model found when it looked into a finding. ITS WORDS ARE
// THE MODEL'S, over records that can quote anybody: what they may say was checked before they
// were kept ([advisor.Shown.Check]).
type AdvisorLook struct {
	// Run is the look's own id, which each thing it did by itself names ([AdvisorAct.Run]).
	Run     string              `json:"run"`
	At      time.Time           `json:"at"`
	Outcome advisor.LookOutcome `json:"outcome"`
	// Cause is what causes the finding and Advice what to do about it, each "" where the
	// look had nothing it could say.
	Cause  string `json:"cause" untrusted:"fence"`
	Advice string `json:"advice" untrusted:"fence"`
	// Read is what it read to find that, in the engine's words.
	Read []string `json:"read"`
}

// lookOf is the last look into row's finding, nil where nothing looked into it.
func lookOf(row advisordomain.FindingRow) *AdvisorLook {
	if row.Look == nil {
		return nil
	}
	return &AdvisorLook{Run: row.Look.Run, At: row.LookedAt, Outcome: advisor.LookOutcome(row.Look.Outcome),
		Cause: row.Look.Cause, Advice: row.Look.Advice, Read: nonNil(row.Look.Read)}
}

// startFromLook is what a question about a finding says once a look found something. It names
// where the answer stands and never repeats it: the question is sent as the person's own.
const startFromLook = "The Advisor looked into this finding already: start from the cause and the advice of its look, " +
	"and check that they still hold."

// afterLook is a finding's actions once look is known: what reads as a bug in Crewlet is
// drafted as an issue first, and a question to Ask Crewlet starts from what the look found.
func afterLook(actions AdvisorActions, look *AdvisorLook) AdvisorActions {
	ask := actions.Primary
	if look == nil || look.Cause == "" || ask == nil || ask.Kind != ActionAsk || ask.Question == nil {
		return actions
	}
	question := *ask.Question + " " + startFromLook
	told := *ask
	told.Question = &question
	actions.Primary = &told
	if look.Outcome == advisor.LookBug {
		actions.Primary = draftIssue()
		actions.Secondary = append([]AdvisorAction{told}, actions.Secondary...)
	}
	return actions
}

// beingLookedInto reports whether the Advisor's model is looking into row's finding now: a
// look begun for it has neither answered it nor ended, and began within the longest a run
// goes on ([duty.DeepLongest]), past which its holder stopped.
func (s Sources) beingLookedInto(ctx context.Context, row advisordomain.FindingRow) (bool, error) {
	looks, err := s.Advisor.Looks(ctx, advisorFresh)
	if err != nil {
		return false, advisorUnreadable(err)
	}
	return slices.ContainsFunc(looks, func(l advisordomain.RunRow) bool {
		return l.Status == "" && slices.Contains(l.Findings, row.ID) && (row.Look == nil || row.Look.Run != l.ID) &&
			advisor.FleetReading(s.FleetTime).DeadlinesPassedBy().Sub(l.RequestedAt) < duty.DeepLongest
	}), nil
}
