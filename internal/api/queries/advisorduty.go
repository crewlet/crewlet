package queries

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/coord"
)

// THE ADVISOR'S DUTY OVER THIS NODE'S SOURCES (ADR-0164): what a run reads is
// what the advisor read on every request before it kept its findings, the
// reads [Sources.advisorRead] makes, with the atlas read as the engine reads it.

// AdvisorDuty is the Advisor's duty over this node's sources, writing to log,
// holding claim (nil on a node with no fleet); its deep run and its looks
// ask the engine's questions through ask (ADR-0166), and its looks do by
// themselves what acts holds, nil on a node that can do nothing so (ADR-3361).
func (s Sources) AdvisorDuty(log duty.Log, claim func(context.Context) (bool, error), ask AskQuestion,
	acts modelpass.Acts) *duty.Duty {

	d := &duty.Duty{Log: log, Read: advisorObserver{s: s, ask: ask}, Claim: claim, NewID: uuid.NewString,
		Now: s.reading, Zone: s.zone, Fleet: s.FleetTime}
	if s.AdvisorModel != nil {
		d.Model = &modelpass.Service{Models: s.AdvisorModel, Read: s.advisorModelData}
		d.Deep = &modelpass.DeepService{Models: s.AdvisorModel, Read: s.advisorDeepData(ask),
			Bounds: advisorDeepBounds}
		d.Look = &modelpass.LookService{Models: s.AdvisorModel, Read: s.advisorLookData(ask, acts),
			Bounds: advisorLookBounds}
	}
	return d
}

// advisorObserver is the duty's reading of the company through s.
type advisorObserver struct {
	s Sources
	// ask answers the questions a finding's premise reads.
	ask AskQuestion
}

var (
	_ duty.Reader    = advisorObserver{}
	_ duty.DayReader = advisorObserver{}
)

// Observe reads the company at now: every finding the rule groups raise, each
// over the span its group reads, the sources it could not read, and the
// subjects the company still has.
func (o advisorObserver) Observe(ctx context.Context, now time.Time) (duty.Observed, error) {
	answer, company, err := o.s.advisorReading(ctx, now)
	if err != nil {
		return duty.Observed{}, err
	}
	if company == nil {
		return duty.Observed{Unread: []string{}}, nil
	}
	answer = o.s.advisedOfAtlas(ctx, answer, now)
	week := advisor.Span{From: now.Add(-advisor.Window), To: now}
	read := advisor.Span{From: now, To: now}
	out := duty.Observed{Unread: answer.Unread, Silent: answer.Silent, Partial: answer.Partial,
		Held: func(subject advisor.Subject) bool { return advisor.SubjectHeld(company, subject) }}
	for _, f := range answer.Findings {
		span := read
		if advisor.GroupOf(f) == advisor.GroupEvidence {
			span = week
		}
		out.Observations = append(out.Observations, advisor.Observe(f, span, answer.Revision))
	}
	return out, nil
}

// setupSignature is what people and integrations change of the setup a run reads.
type setupSignature struct {
	Revision     string            `json:"revision"`
	Integrations map[string]string `json:"integrations"`
	Paused       []string          `json:"paused"`
}

// engineSignature is what the engine says of itself, each part by name alone: how often an
// error came, or since when an alarm stands, moves with no change to what is found.
type engineSignature struct {
	Defects []string `json:"defects"`
	// Errors is each error that keeps coming back and no alarm explains, and Alarms each
	// alarm that stays ([standing]), one whose run is not over included, so one that comes
	// and goes moves nothing.
	Errors []string `json:"errors"`
	Alarms []string `json:"alarms"`
	// Silent is each live node that has not said what it logged, or which alarms it has: a
	// run closes none of these findings while one is, so another follows once it has spoken.
	Silent []string `json:"silent"`
}

// Signature is what a run is worth starting early for: the company's revision, each
// integration's last reconcile and every paused seat; and every defect of the engine's own
// the project has not been told of, error that keeps coming back and alarm that stays. An
// integration's findings are read by the digest its status names, never themselves: the
// signature is read every duty tick.
func (o advisorObserver) Signature(ctx context.Context) (duty.Signature, error) {
	if o.s.Config == nil {
		return duty.Signature{}, nil
	}
	setup, err := o.setupSignature(ctx)
	if err != nil {
		return duty.Signature{}, err
	}
	engine, err := o.engineSignature(ctx)
	if err != nil {
		return duty.Signature{}, err
	}
	out := duty.Signature{}
	if out.Setup, err = digestOf(setup); err != nil {
		return duty.Signature{}, err
	}
	out.Engine, err = digestOf(engine)
	return out, err
}

// setupSignature reads the setup's half.
func (o advisorObserver) setupSignature(ctx context.Context) (setupSignature, error) {
	_, revision, err := o.s.Config.FleetCompany(ctx)
	if err != nil {
		return setupSignature{}, err
	}
	sig := setupSignature{Revision: revision, Integrations: map[string]string{}, Paused: []string{}}
	if states, known := o.s.reconcileStatuses(ctx); known {
		for kind, state := range states {
			sig.Integrations[kind] = state.FindingsRecord.SHA256
		}
	}
	if o.s.Pauses != nil {
		var pauses []coord.SeatPause
		if pauses, err = o.s.Pauses.ListSeatPauses(ctx); err != nil {
			return setupSignature{}, err
		}
		for _, p := range pauses {
			sig.Paused = append(sig.Paused, p.Seat.String())
		}
		slices.Sort(sig.Paused)
	}
	return sig, nil
}

// engineSignature reads the engine's half.
func (o advisorObserver) engineSignature(ctx context.Context) (engineSignature, error) {
	sig := engineSignature{Defects: []string{}, Errors: []string{}, Alarms: []string{}, Silent: []string{}}
	if o.s.IssueReports != nil {
		defects, err := o.s.IssueReports.Untold(ctx)
		if err != nil {
			return engineSignature{}, err
		}
		for _, d := range defects {
			sig.Defects = append(sig.Defects, fmt.Sprintf("%s held=%t", d.Fingerprint, d.Held))
		}
		slices.Sort(sig.Defects)
	}
	if o.s.Coord == nil || o.s.NodeStatuses == nil {
		return sig, nil
	}
	leases, records, err := o.s.liveStatuses(ctx, coord.NodeStatusRead{Errors: true, Alarms: true})
	if err != nil {
		return engineSignature{}, err
	}
	fleet := o.s.alarmsOf(leases)
	logged, alarms := engineErrorsOf(leases, fleet, records), standing(fleet, o.s.companyRuns(records))
	for _, e := range logged.Errors {
		if e.Recurring && len(e.ExplainedBy) == 0 {
			sig.Errors = append(sig.Errors, e.Name)
		}
	}
	slices.Sort(sig.Errors)
	for _, a := range alarms.Settled {
		sig.Alarms = append(sig.Alarms, a.Key())
	}
	for _, a := range alarms.Lapsed {
		sig.Alarms = append(sig.Alarms, a.Key())
	}
	slices.Sort(sig.Alarms)
	sig.Silent = slices.Compact(slices.Sorted(slices.Values(append(logged.Silent, alarms.Silent...))))
	return sig, nil
}

// digestOf is a half's digest.
func digestOf(half any) (string, error) {
	raw, err := json.Marshal(half)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// advisorModelData is what a model pass reads at now: the reads the rule pass
// makes, over the redacted document, and the rule findings they raise, which
// the model never repeats.
func (s Sources) advisorModelData(ctx context.Context, now time.Time) (modelpass.Data, error) {
	in, ev, company, err := s.advisorInputs(ctx, now)
	if err != nil {
		return modelpass.Data{}, err
	}
	if company == nil {
		return modelpass.Data{}, errNoCompanyYet
	}
	answer := advisor.ReadWithEvidence(in, ev)
	return modelpass.Data{Company: in.Company, Revision: in.Revision, Evidence: ev, Rules: answer.Findings,
		Unread: answer.Unread}, nil
}

// errNoCompanyYet is a model pass asked of a deployment before its first import.
var errNoCompanyYet = errors.New("queries: this deployment has imported no company yet, so there is nothing to read")

// Holds asks a finding's premise again, as the Advisor: whether the number at
// its path still compares as it did. A number no longer there is a premise
// that no longer holds; a read off the allowlist, or one that fails, says
// nothing either way.
func (o advisorObserver) Holds(ctx context.Context, p advisor.Premise) (bool, error) {
	if !slices.ContainsFunc(advisorReads, func(q modelpass.Question) bool { return q.Name == p.Read }) {
		return false, errors.New("queries: a premise reads " + p.Read + ", which is not a read the Advisor may ask")
	}
	answer, err := advisorAsks{ask: o.ask, may: advisorReads}.Answer(ctx, p.Read, p.Params)
	if err != nil {
		return false, err
	}
	v, err := advisor.DecodeAnswer(answer)
	if err != nil {
		return false, err
	}
	n, found := advisor.ReadPath(v, p.Path)
	return found && p.Holds(n), nil
}
