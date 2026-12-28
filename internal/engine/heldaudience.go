package engine

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A held call is put to the people its tool's approver policy admits, never to
// the seat's manager chain as such and never to an agent: no agent may approve a
// call, so one put to an agent reaches nobody who may answer. An SSH operate
// command's approvers are the administrators and integrations.ssh.approvers
// (ssh.operate.approve), after the people a delegated-decisions rule names
// where the call was put to delegates; a merge's or a deploy's are its rule's
// escalate_to, the seat's leads and the administrators (release.approve); any
// other's are the seat's leads and the administrators (tools.approve).

// heldAudienceRead bounds the directory read that names the administrators, and
// heldAudienceOwn is what of it is kept for this node's own rows: local pages of
// [iamdomain.MaxPageSize] people, each milliseconds. The six seconds before them are
// [peerCheckBudget]'s, so other nodes gone silent never leave a call put to nobody.
const (
	heldAudienceRead = 10 * time.Second
	heldAudienceOwn  = heldAudienceRead - peerCheckBudget
)

// heldAudience is who run's held call is put to: the people its approver
// policy names, then every administrator holding a seat, each once, people
// alone, in that order.
func heldAudience(company *Company, run sandbox.PendingRun, admins []string) sandbox.Audience {
	o := company.Org
	var out []string
	add := func(handle string) {
		r := o.Role(handle)
		if r == nil || !r.IsHuman() || slices.Contains(out, r.Handle()) {
			return
		}
		out = append(out, r.Handle())
	}
	// A CALL PUT TO DELEGATES reaches people only once escalated, and then
	// the ones its rule names for that first (ADR-0125).
	if d := run.HeldCall.Delegation; d != nil && company.Config != nil && d.Rule >= 1 &&
		d.Rule <= len(company.Config.DelegatedDecisions.Rules) {
		for _, handle := range company.Config.DelegatedDecisions.Rules[d.Rule-1].EscalateTo {
			add(handle)
		}
	}
	switch run.HeldCall.Approvers {
	case sandbox.HeldApproversSSH:
		if s := company.SSH(); s != nil {
			for _, handle := range s.Approvers {
				add(handle)
			}
		}
	case sandbox.HeldApproversAdmin:
		// ROUTED ONLY: the people the product's block or the module's
		// connection lists see it first, and only an administrator may answer
		// it (ADR-0171).
		if company.Config != nil {
			first := company.Config.Integrations.Connections[run.HeldCall.Server].Approvers
			if kind, ok := growth.KindOfTool(run.HeldCall.Tool); ok {
				first = company.Config.Integrations.GrowthApprovers(kind)
			}
			for _, handle := range first {
				add(handle)
			}
		}
	case sandbox.HeldApproversRelease:
		if company.Config != nil {
			for _, handle := range company.Config.DelegatedDecisions.EscalateFor(delegated.Kind(run.HeldCall.Act)) {
				add(handle)
			}
		}
		for _, handle := range leadChain(o, o.SeatByHandle(run.AgentHandle)) {
			add(handle)
		}
	default:
		for _, handle := range leadChain(o, o.SeatByHandle(run.AgentHandle)) {
			add(handle)
		}
	}
	for _, handle := range admins {
		add(handle)
	}
	return sandbox.Audience{Handles: out}
}

// SSH is the company's SSH integration block, nil where it has none.
func (c *Company) SSH() *config.SSH {
	if c == nil || c.Config == nil {
		return nil
	}
	return c.Config.Integrations.SSH
}

// peoplePages reads one page of the directory.
type peoplePages func(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error)

// adminSeats is the seat of every administrator who may act, as the people pages
// read them ([PeopleRows]), or by this node's own rows where those can't be read. A
// node without `data` has none, and reads another's ([Engine.peopleElsewhere]): held to
// what it was last shown, then to nothing.
func (e *Engine) adminSeats() []string {
	ctx, cancel := context.WithTimeout(context.Background(), heldAudienceRead)
	defer cancel()
	reader := e.IAM()
	switch {
	case reader != nil:
		return adminSeatsOn(ctx, e.PeopleRows().People, reader.People)
	case e.router == nil:
		log.WarnContext(ctx, "admin_seats_unread", "error", "no data node to ask",
			"detail", "no administrator is told of a held call, nor named as one who may allow a run's step")
		return nil
	}
	return adminSeatsOn(ctx, e.peopleElsewhere(e.peopleShown.through()), e.peopleElsewhere(iamdomain.Through{}))
}

// peopleElsewhere pages the directory of the data nodes on rows that hold what from
// names, or on any where that is unknown; each page after the first is at least as new
// as the one before it.
func (e *Engine) peopleElsewhere(from iamdomain.Through) peoplePages {
	return func(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
		saw := func(at iamdomain.Through) {
			from = at
			e.peopleShown.saw(at)
		}
		if !from.Known() {
			return e.router.AnyPeople(saw).People(ctx, q)
		}
		return e.router.People(from, saw).People(ctx, q)
	}
}

// adminSeatsOn reads them by shown and, where that fails, by old as well.
//
// UNLIKE A PEOPLE PAGE IT FALLS BACK TO ROWS THAT MAY BE OLD: a held call nobody
// hears of is worse than one a former administrator is told of, who may not answer
// it, since who may is decided on the answer ([runanswer.HeldCall]). Whoever was
// read before a failed page is told too.
func adminSeatsOn(ctx context.Context, shown, old peoplePages) []string {
	asked, cancel := context.WithTimeout(ctx, heldAudienceRead-heldAudienceOwn)
	defer cancel()
	out, err := administrators(asked, shown)
	if err == nil {
		return out
	}
	log.WarnContext(ctx, "admin_seats_on_old_rows", "error", err.Error(),
		"detail", "the administrators a held call is put to, and who may allow a run's step, are read off "+
			"rows that may be old, so one made an administrator since may be left out")
	more, err := administrators(ctx, old)
	if err != nil {
		log.WarnContext(ctx, "admin_seats_unread", "error", err.Error(),
			"detail", "of the administrators, only those read so far are told of a held call or may allow a run's step")
	}
	return append(out, more...)
}

// administrators is the seat of every administrator who may act, page by page, and
// those read before a page that failed beside its error.
func administrators(ctx context.Context, people peoplePages) ([]string, error) {
	var out []string
	for after := ""; ; {
		page, err := people(ctx, iamdomain.PeopleQuery{After: after, Limit: iamdomain.MaxPageSize,
			Stage: iam.StageActive})
		if err != nil {
			return out, err
		}
		for _, p := range page.People {
			if p.Kind == iam.KindPerson && p.Seat != "" && slices.Contains(p.Grants, iam.GrantAdmin) {
				out = append(out, p.Seat)
			}
		}
		if page.Next == "" {
			return out, nil
		}
		after = page.Next
	}
}
