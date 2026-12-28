package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/words"
)

// THE PERSON'S SEAT GOAL ON A SETUP PLAN (ADR-0186): the model names the
// agent and the level the person's words settle, and the engine binds both
// against the integration's Agents tab, read as the person; every value the
// plan's seat steps carry (the entries, the identity to invite, the
// permissions to give, the row's words) is read here, never written by a model.

// accessAnswer is kind's Agents tab read through read.
func (s *Service) accessAnswer(ctx context.Context, read exec.Grant, kind string) (seataccess.Answer, error) {
	resp, err := s.dispatcher.Do(ctx, read, catalog.AccessRead(kind))
	switch {
	case err != nil:
		return seataccess.Answer{}, err
	case resp.Status != http.StatusOK:
		return seataccess.Answer{}, &PlanRefused{Status: resp.Status, Body: resp.Body}
	}
	var answer seataccess.Answer
	if err := json.Unmarshal(resp.Body, &answer); err != nil {
		return seataccess.Answer{}, fmt.Errorf("assistant: %s's access: %w", kind, err)
	}
	return answer, nil
}

// seatLane is kind's one seat lane, false where it has none or several (an
// agent's access there is set lane by lane with set_seat_access).
func seatLane(kind string) (seataccess.Lane, bool) {
	lanes := seataccess.LanesOf(integration.Kind(kind))
	if len(lanes) != 1 {
		return "", false
	}
	return lanes[0], true
}

// bindSeat is the seat goal agent and access name at the integration setup is
// of, bound against its Agents tab as the person reads it: an agent the tab
// lists, by handle or name, and a level of the lane's own, by id or exact name
// ("" for none yet).
func (s *Service) bindSeat(ctx context.Context, read exec.Grant, setup plan.Setup, agent, access string) (wire.PlanSeat, error) {
	kind, name := setup.Kind, setup.Name()
	lane, ok := seatLane(kind)
	if !ok {
		return wire.PlanSeat{}, fmt.Errorf("%w: %s sets no single agent lane, so set the agent's access "+
			"there with set_seat_access", ErrPlanStep, name)
	}
	answer, err := s.agentsTab(ctx, read, setup)
	if err != nil {
		return wire.PlanSeat{}, err
	}
	seats := make([]wire.PlanSeat, 0, len(answer.Seats))
	for _, seat := range answer.Seats {
		if !seat.Departed {
			seats = append(seats, wire.PlanSeat{Handle: seat.Handle, Name: seat.Name, Lane: string(lane),
				LaneName: answer.LaneName(lane)})
		}
	}
	bound, ok := plan.SeatNamed(seats, agent)
	if !ok {
		handles := make([]string, 0, len(seats))
		for _, seat := range seats {
			handles = append(handles, seat.Handle)
		}
		return wire.PlanSeat{}, fmt.Errorf("%w: no agent %q at %s; the agents are %s", ErrPlanStep, agent,
			name, words.Or(handles))
	}
	var offer seataccess.Options
	for _, o := range answer.Options {
		if o.Lane == lane {
			offer = o
		}
	}
	levels := offer.Levels
	switch {
	case len(offer.Permissions) > 0:
		// GRANTED PERMISSION BY PERMISSION: no one level a goal settles.
		return wire.PlanSeat{}, fmt.Errorf("%w: %s grants an agent permission by permission, so set %s's "+
			"there with set_seat_access", ErrPlanStep, name, bound.Name)
	case strings.TrimSpace(access) == "":
		return bound, nil
	case len(levels) == 0:
		return wire.PlanSeat{}, fmt.Errorf("%w: %s has no levels; leave access out", ErrPlanStep, name)
	}
	names := make([]string, 0, len(levels))
	for _, l := range levels {
		if l.ID == strings.TrimSpace(access) || strings.EqualFold(l.Name, strings.TrimSpace(access)) {
			bound.Level, bound.LevelName = l.ID, l.Name
			return bound, nil
		}
		names = append(names, l.Name)
	}
	return wire.PlanSeat{}, fmt.Errorf("%w: %q is no level at %s; its levels are %s", ErrPlanStep, access,
		name, words.Or(names))
}

// agentsTab is the Agents tab of the integration setup is of, read as the person.
//
// A MODULE NOBODY CONNECTED HAS NONE YET, and it is answered here as it will be then:
// each of the company's agents may be on it, at one of the levels its file has.
func (s *Service) agentsTab(ctx context.Context, read exec.Grant, setup plan.Setup) (seataccess.Answer, error) {
	if setup.Module == nil || setup.Configured {
		return s.accessAnswer(ctx, read, setup.Kind)
	}
	out := seataccess.Answer{Kind: integration.Kind(setup.Kind), Name: setup.Name()}
	c, o := s.company()
	if d, installed := c.Module(setup.Module.Name); installed {
		out.Options = []seataccess.Options{{Lane: seataccess.Lane(setup.Kind), Levels: seataccess.ModuleLevels(d),
			Permissions: seataccess.ModulePermissions(d)}}
	}
	if o != nil {
		for role := range o.AllRoles() {
			if role.IsAgent() {
				out.Seats = append(out.Seats, seataccess.SeatAnswer{Handle: role.Handle(), Name: role.Name})
			}
		}
	}
	return out, nil
}

// readSeat is what seat's steps read of it now through read: its lane as
// the document holds it, its row in words, its own identity where a person
// invites it at the vendor, and what the company's connection lists. A read
// that fails leaves the row unread, so no seat step reads done on it.
func (s *Service) readSeat(ctx context.Context, read exec.Grant, setup plan.Setup, seat wire.PlanSeat) plan.SeatRead {
	kind, lane := setup.Kind, seataccess.Lane(seat.Lane)
	answer, err := s.agentsTab(ctx, read, setup)
	if err != nil {
		return plan.SeatRead{}
	}
	out := plan.SeatRead{Integration: answer.LaneName(lane)}
	for _, o := range answer.Options {
		if o.Lane != lane {
			continue
		}
		out.Levelled, out.Scoped, out.ScopeRequired = len(o.Levels) > 0, o.Scoped, o.ScopeRequired
		if o.ScopeUnlisted == "" {
			out.Listed, out.Names = o.Listing(), o.ScopeNames
		}
	}
	i := slices.IndexFunc(answer.Seats, func(a seataccess.SeatAnswer) bool { return a.Handle == seat.Handle })
	if i < 0 {
		return out
	}
	la := answer.Seats[i].Lanes[lane]
	out.Enabled, out.Level, out.Scope = la.Desired.Enabled, la.Desired.Level, slices.Clone(la.Desired.Scope)
	if view, ok := seataccess.RowOf(answer, seat.Handle, lane); ok && la.Desired.Enabled {
		out.Status, out.StatusLabel, out.Reason, out.Refusal = view.Status, view.StatusLabel, view.Reason,
			view.Refusal
	}
	if id := la.Identity; id != nil && id.Offered && invitedAtVendor(kind, lane) {
		out.Identity = &plan.SeatIdentity{Status: id.Status, Said: id.Said, CheckedAt: id.CheckedAt}
		if g := id.Guide; g != nil {
			out.Identity.Email, out.Identity.Needs = g.Name, g.Role
			for _, step := range g.Steps {
				out.Identity.Pages = append(out.Identity.Pages, step.Text.URLs()...)
			}
		}
		if id.Problem != nil && id.Problem.Body != "" {
			out.Identity.Said = id.Problem.Body
		}
	}
	return out
}

// invitedAtVendor reports a lane whose agent's identity is its own for good
// and a person invites at the vendor (a Google identity, ADR-0172): the one
// a seat goal's invite step is for.
func invitedAtVendor(kind string, lane seataccess.Lane) bool {
	v, ok := seataccess.Lookup(integration.Kind(kind))
	if !ok {
		return false
	}
	spec, ok := v.Catalog().Lane(lane)
	return ok && spec.Identity.Standing && slices.Contains(spec.Identity.Ways, seataccess.WayInvited)
}
