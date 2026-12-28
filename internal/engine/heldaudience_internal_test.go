package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A HELD CALL IS PUT TO WHO MAY APPROVE IT, NEVER AN AGENT. An SSH operate
// command waits on the approvers integrations.ssh.approvers names and every
// administrator holding a seat, not on the asking seat's manager, an agent
// here, whatever label the run named; any other held call waits on the
// people among the seat's leads and the administrators. An agent is never in
// either, even one an administrator's list would name. A module's call that asks an
// administrator is put first to the people its own connection names.
//
// Mutation: resolve a held call's label as any other question's, and the
// manager agent is its whole audience.
func TestAHeldCallIsPutToWhoMayApproveIt(t *testing.T) {
	t.Parallel()
	company := &Company{Org: audienceChart(t), Config: &config.Company{
		Integrations: config.Integrations{SSH: &config.SSH{Approvers: []string{"ada", "qa"}},
			Connections: map[string]config.Connection{"desk_eu": {Module: "desk", Approvers: []string{"ada"}}, "desk_us": {Module: "desk"}}}}}
	operate := sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Audience: sandbox.AskToManager,
		HeldCall: &sandbox.HeldCall{ID: "h1", Tool: "ssh_operate", Fixed: true, Approvers: sandbox.HeldApproversSSH}}
	mcp := sandbox.PendingRun{TurnID: "t2", AgentHandle: "swe", Audience: sandbox.AskToManager,
		HeldCall: &sandbox.HeldCall{ID: "h2", Server: "tracker", Tool: "tr_close_issue"}}
	refund := func(desk string) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: "t3", AgentHandle: "swe", Audience: sandbox.AskToManager, HeldCall: &sandbox.HeldCall{
			ID: "h3", Server: desk, Raw: "refund", Tool: desk + "_refund", Fixed: true, Approvers: sandbox.HeldApproversAdmin}}
	}
	for _, c := range []struct {
		name   string
		run    sandbox.PendingRun
		admins []string
		want   []string
	}{
		{"an operate command", operate, []string{"founder", "cto"}, []string{"ada", "founder"}},
		{"an MCP tool's call", mcp, []string{"ada"}, []string{"founder", "ada"}},
		{"a module's call that names who hears first", refund("desk_eu"), []string{"founder", "ada"}, []string{"ada", "founder"}},
		{"one that names nobody", refund("desk_us"), []string{"founder", "ada"}, []string{"founder", "ada"}},
	} {
		got := heldAudience(company, c.run, c.admins)
		if got.Fallback || !slices.Equal(got.Handles, c.want) {
			t.Errorf("%s is put to %+v, want %v", c.name, got, c.want)
		}
		for _, handle := range got.Handles {
			if !company.Org.Role(handle).IsHuman() {
				t.Errorf("%s is put to the agent %s", c.name, handle)
			}
		}
	}
	e := &Engine{}
	e.epoch.current.Store(company)
	if got := (audienceResolver{engine: e}).ResolveAudience(operate, sandbox.AskToManager); got.Fallback ||
		!slices.Equal(got.Handles, []string{"ada"}) {
		t.Errorf("the park puts an operate command to %+v, want its named approver", got)
	}
}

// adminAt is an administrator holding seat.
func adminAt(seat string) iamdomain.PersonRow {
	return iamdomain.PersonRow{ID: "p-" + seat, Kind: iam.KindPerson, Seat: seat, Grants: []iam.Grant{iam.GrantAdmin}}
}

// seatPages is a directory of one administrator a page, in order, whose page after
// them fails with then, or is never answered where then is errPagesSilent.
func seatPages(then error, seats ...string) peoplePages {
	return func(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
		n := 0
		if q.After != "" {
			n = slices.Index(seats, q.After) + 1
		}
		switch {
		case n < len(seats):
			page := iamdomain.PeoplePage{People: []iamdomain.PersonRow{adminAt(seats[n])}}
			if n+1 < len(seats) || then != nil {
				page.Next = seats[n]
			}
			return page, nil
		case errors.Is(then, errPagesSilent):
			<-ctx.Done()
			return iamdomain.PeoplePage{}, ctx.Err()
		}
		return iamdomain.PeoplePage{}, then
	}
}

var errPagesSilent = errors.New("nobody answers")

// A HELD CALL IS PUT TO THE ADMINISTRATORS THE PEOPLE PAGES SHOW, and to those on
// this node's own rows where they can't be read, whoever was read before included:
// one nobody hears of would wait for ever. Nodes that stay silent leave the own rows
// their time.
//
// Mutations: fall back to nothing; forget who was read before the failure; ask the
// own rows whatever was read; give the other nodes the whole time.
func TestAHeldCallsAdministratorsAreReadWhereSomebodyAnswers(t *testing.T) {
	t.Parallel()
	refused := errors.New("no data node took it")
	for name, tc := range map[string]struct {
		shown, own peoplePages
		want       []string
		waited     time.Duration
	}{
		"the pages are read":        {shown: seatPages(nil, "ada", "grace"), own: seatPages(nil, "old"), want: []string{"ada", "grace"}},
		"they can't be":             {shown: seatPages(refused), own: seatPages(nil, "old"), want: []string{"old"}},
		"the second page can't be":  {shown: seatPages(refused, "ada"), own: seatPages(nil, "old"), want: []string{"ada", "old"}},
		"nobody answers":            {shown: seatPages(errPagesSilent), own: seatPages(nil, "old"), want: []string{"old"}, waited: 6 * time.Second},
		"the own rows fail as well": {shown: seatPages(refused), own: seatPages(refused, "old"), want: []string{"old"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), heldAudienceRead)
				defer cancel()
				begun := time.Now()
				left := time.Duration(0)
				own := func(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
					if due, bounded := ctx.Deadline(); bounded {
						left = time.Until(due)
					}
					return tc.own(ctx, q)
				}
				if got := adminSeatsOn(ctx, tc.shown, own); !slices.Equal(got, tc.want) {
					t.Errorf("a held call is put to %v, want %v", got, tc.want)
				}
				if waited := time.Since(begun); waited != tc.waited {
					t.Errorf("read for %s, want %s", waited, tc.waited)
				}
				if tc.waited > 0 && left != 4*time.Second {
					t.Errorf("the own rows were left %s, want four seconds", left)
				}
			})
		})
	}
}

// administering is a data node's directory holding one administrator, at the seat
// "elsewhere".
type administering struct{ listed }

func (administering) People(context.Context, iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
	return iamdomain.PeoplePage{People: []iamdomain.PersonRow{adminAt("elsewhere")}}, nil
}

// THE ADMINISTRATORS ARE READ AS THE PEOPLE PAGES ARE: this node's own while they
// hold what a page showed last, another node's once they don't, and its own again
// where that one is behind too. A page of its own says which record its rows hold.
//
// Mutations: read this node's own rows alone; leave [Engine.identityWritten] unknown.
func TestAHeldCallsAdministratorsAreThePeoplePages(t *testing.T) {
	t.Parallel()
	node := bootDirectoryNode(t, nil)
	_, err := node.IAMWriter().Create(t.Context(), iamdomain.Creation{PersonID: uuid.Must(uuid.NewV7()).String(),
		Kind: iam.KindPerson, Stage: iam.StageActive, Name: "Dana", Email: "dana@example.com", Login: "dana.founder",
		Seat: founderSeat, Grants: []iam.Grant{iam.GrantAdmin}, LinkExpiresAt: node.FleetTime().DeadlineIn(time.Hour),
		OpID: statelog.NewOpID(time.Now(), "case"), Reason: "a case"})
	if err != nil {
		t.Fatal(err)
	}
	served := &directoryCopy{}
	e := statelessWithDirectoryOver(t, served, func(q estate.Asker) estate.Asker { return q })
	e.core.Store(node.core.Load())
	asks := func(want string) {
		t.Helper()
		if got := e.adminSeats(); !slices.Equal(got, []string{want}) {
			t.Errorf("the administrators are %v, want %s", got, want)
		}
	}
	asks(founderSeat)
	shown := e.peopleShown.through()
	if !shown.Known() || shown.At.Seq == 0 || shown != node.identityWritten() {
		t.Fatalf("a page of its own rows is recorded at %+v, want its last record, %+v", shown, node.identityWritten())
	}
	further := shown
	further.At.Seq += 100
	e.peopleShown.saw(further)
	served.listBy(administering{listed{node: "there", through: further}})
	asks("elsewhere")
	served.listBy(administering{listed{node: "there", through: shown}})
	asks(founderSeat)
}

// inPages is a data node's directory of one administrator a page, on rows it says hold
// through.
type inPages struct {
	listed
	pages peoplePages
}

func (d inPages) People(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
	return d.pages(ctx, q)
}

// A NODE WITHOUT `data` PUTS A HELD CALL TO THE ADMINISTRATORS A DATA NODE NAMES, and
// goes on doing so where that node's rows are older than those it was shown, or on a
// log made since. A list's pages never go back, and with no node answering the call
// has its approvers.
//
// Mutations: name nobody on a node with no directory; hold the second reading to the
// first one's rows; leave a page to any rows whatever the one before it held.
func TestANodeWithoutDataPutsAHeldCallToTheAdministrators(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		e := statelessWithDirectory(t, served)
		if e.IAM() != nil {
			t.Fatal("the node holds a directory, and this case is about one that doesn't")
		}
		at := func(through iamdomain.Through) inPages {
			return inPages{listed{node: "there", through: through}, seatPages(nil, "ada", "grace")}
		}
		remade := peopleThrough(3)
		remade.KeyedTo = remade.KeyedTo.Add(time.Hour)
		for _, tc := range []struct {
			name    string
			through iamdomain.Through
		}{{"the first it asks", peopleThrough(50)}, {"older rows", peopleThrough(40)}, {"another log", remade}} {
			served.listBy(at(tc.through))
			if got := e.adminSeats(); !slices.Equal(got, []string{"ada", "grace"}) {
				t.Errorf("%s: a held call is put to %v, want both administrators", tc.name, got)
			}
		}

		served.listBy(at(peopleThrough(50)))
		pages := e.peopleElsewhere(iamdomain.Through{})
		first, err := pages(t.Context(), iamdomain.PeopleQuery{})
		if err != nil || first.Next != "ada" {
			t.Fatalf("the first page is %+v, %v", first, err)
		}
		served.listBy(at(peopleThrough(49)))
		if next, err := pages(t.Context(), iamdomain.PeopleQuery{After: first.Next}); err == nil {
			t.Errorf("a page older than the one before it was answered: %+v", next)
		}
		served.listBy(at(peopleThrough(51)))
		if next, err := pages(t.Context(), iamdomain.PeopleQuery{After: first.Next}); err != nil || len(next.People) != 1 {
			t.Errorf("a page as new as the one before it is %+v, %v", next, err)
		}

		served.listBy(nil)
		if got := e.adminSeats(); len(got) != 0 {
			t.Errorf("with no node answering a held call is put to %v", got)
		}
		if got := (&Engine{}).adminSeats(); len(got) != 0 {
			t.Errorf("with no node to ask a held call is put to %v", got)
		}
	})
}
