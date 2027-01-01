package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// boxesHere is the jobs in the boxes on a node's host, as a case has them.
type boxesHere struct {
	jobs []sandbox.HostedJob
	// unread is what keeps them from being told, nil for nothing.
	unread error
	// deathless are the launches whose jobs work on after their kill, and ended each that was
	// told to end, in turn.
	deathless, ended []string
}

func (b *boxesHere) Hosted(context.Context) ([]sandbox.HostedJob, error) {
	return slices.Clone(b.jobs), b.unread
}

func (b *boxesHere) EndHosted(_ context.Context, jobs []sandbox.HostedJob) (unended []string) {
	for _, job := range jobs {
		launch := job.Run.LaunchID
		b.ended = append(b.ended, launch)
		if slices.Contains(b.deathless, launch) {
			unended = append(unended, launch)
			continue
		}
		for i := range b.jobs {
			b.jobs[i].AtWork = b.jobs[i].AtWork && b.jobs[i].Run.LaunchID != launch
		}
	}
	return unended
}

// jobOf is agent's job in a box, which works on or is over.
func jobOf(agent, launch string, atWork bool) sandbox.HostedJob {
	return sandbox.HostedJob{Run: sandbox.PendingRun{TurnID: "t-" + launch, LaunchID: launch, AgentHandle: agent},
		AtWork: atWork}
}

func atWork(agent string) sandbox.HostedJob   { return jobOf(agent, agent, true) }
func finished(agent string) sandbox.HostedJob { return jobOf(agent, agent, false) }

// toldToEnd is job, whose end is decided.
func toldToEnd(job sandbox.HostedJob) sandbox.HostedJob {
	job.Ending = true
	return job
}

// waitsFor is node-a's wait for what is in here, where another node may run the agents that
// elsewhere names; the launches it has whoever reads their boxes told of go to told.
func (b *boxesHere) waitsFor(elsewhere map[string]bool, told *[]string) *boxWait {
	return &boxWait{node: "node-a", jobs: b, unended: map[string]bool{},
		elsewhere: func(context.Context) (map[string]bool, error) { return elsewhere, nil },
		ended:     func(run sandbox.PendingRun) { *told = append(*told, run.LaunchID) }}
}

// WHAT IS IN ITS BOXES HOLDS A NODE THAT STOPS: a job at work, and one that is over while another
// node may run its agent, since whoever holds that seat reads it over this node's host. A job whose
// end is decided is ended here, and every one where nobody is to wait, once each; whoever reads its
// box is told at once.
//
// Mutation: go while a job works, or wait for one that nobody else may read; ask whether another
// node would start the agent now, where it only has to be one that may; wait for a job whose end is
// decided, or that outlives its kill, or kill that again and again; end the others too, or tell
// nobody.
func TestWhatIsInItsBoxesHoldsANodeThatStops(t *testing.T) {
	t.Parallel()
	const (
		works = `"ceo" still works in a box on node-a`
		read  = `what "ceo" finished on node-a is still to be collected`
	)
	for name, tc := range map[string]struct {
		jobs      []sandbox.HostedJob
		elsewhere map[string]bool
		hurried   bool
		deathless []string
		holds     string
		ended     []string
	}{
		"nothing is in them":         {},
		"an agent works in one":      {jobs: []sandbox.HostedJob{atWork("ceo")}, holds: works},
		"though it could elsewhere":  {jobs: []sandbox.HostedJob{atWork("ceo")}, elsewhere: map[string]bool{"ceo": true}, holds: works},
		"two do, one of them in two": {jobs: []sandbox.HostedJob{atWork("cto"), atWork("ceo"), jobOf("ceo", "l2", true)}, holds: `"ceo" and "cto" still work in boxes on node-a`},
		"one is through, and another node would take its agent": {jobs: []sandbox.HostedJob{finished("ceo")},
			elsewhere: map[string]bool{"ceo": true}, holds: read},
		"one is through, and another node may take it later": {jobs: []sandbox.HostedJob{finished("ceo")},
			elsewhere: map[string]bool{"ceo": false}, holds: read},
		"one is through, and no other node may take it": {jobs: []sandbox.HostedJob{finished("ceo")},
			elsewhere: map[string]bool{"cto": true}},
		"one works and another is through": {jobs: []sandbox.HostedJob{finished("ceo"), atWork("cto")},
			elsewhere: map[string]bool{"ceo": true},
			holds:     `"cto" still works in a box on node-a and ` + read},
		"the end of one is decided": {jobs: []sandbox.HostedJob{toldToEnd(atWork("ceo")), atWork("cto")},
			holds: `"cto" still works in a box on node-a`, ended: []string{"ceo"}},
		"and another node may take its agent": {jobs: []sandbox.HostedJob{toldToEnd(atWork("ceo"))},
			elsewhere: map[string]bool{"ceo": true}, holds: read, ended: []string{"ceo"}},
		"nobody is to wait": {jobs: []sandbox.HostedJob{atWork("ceo"), atWork("cto"), finished("eng")},
			elsewhere: map[string]bool{"ceo": true}, hurried: true, holds: read, ended: []string{"ceo", "cto"}},
		"one outlives its kill": {jobs: []sandbox.HostedJob{atWork("ceo")}, hurried: true,
			deathless: []string{"ceo"}, ended: []string{"ceo"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var told []string
			here := &boxesHere{jobs: tc.jobs, deathless: tc.deathless}
			wait := here.waitsFor(tc.elsewhere, &told)
			for range 2 {
				why, holds := whyHeld(wait.hold(t.Context(), tc.hurried))
				if holds != (tc.holds != "") || why != tc.holds {
					t.Errorf("the node is held by %q (%v), want by %q", why, holds, tc.holds)
				}
			}
			if !slices.Equal(here.ended, tc.ended) || !slices.Equal(told, tc.ended) {
				t.Errorf("the jobs %v were ended, and whoever reads their boxes told of %v, want both %v", here.ended,
					told, tc.ended)
			}
		})
	}
}

// A NODE THAT ISN'T TO WAIT HAS ITS BOXES READ FOR A MINUTE, and then goes, whatever kept them from
// being read or told apart: what a run spent, and its session, are in them. Any other waits for as
// long as it takes, and either goes at once when nothing is left.
//
// Mutation: go as soon as the jobs are ended; bound every wait, or none; take what couldn't be told
// for nothing there.
func TestOnlyANodeThatIsNotToWaitLeavesItsBoxesUnread(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		here *boxesHere
		// lost is what keeps where the agents may run from being told.
		lost error
		// after is when somebody has read what is in them, zero for never.
		after time.Duration
		says  string
	}{
		"nobody reads them":             {here: &boxesHere{jobs: []sandbox.HostedJob{finished("ceo")}}, says: "still to be collected"},
		"somebody does":                 {here: &boxesHere{jobs: []sandbox.HostedJob{finished("ceo")}}, after: 20 * time.Second, says: "still to be collected"},
		"what is in them can't be told": {here: &boxesHere{unread: errStoreDown}, says: errStoreDown.Error()},
		"who may read them can't be told": {here: &boxesHere{jobs: []sandbox.HostedJob{finished("ceo")}}, lost: errStoreDown,
			says: errStoreDown.Error()},
	} {
		for _, hurried := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					var told []string
					here := &boxesHere{jobs: slices.Clone(tc.here.jobs), unread: tc.here.unread}
					wait := here.waitsFor(map[string]bool{"ceo": true}, &told)
					if tc.lost != nil {
						wait.elsewhere = func(context.Context) (map[string]bool, error) { return nil, tc.lost }
					}
					began := time.Now()
					for time.Since(began) < time.Hour {
						if tc.after > 0 && time.Since(began) >= tc.after {
							here.jobs = nil
						}
						held := wait.hold(t.Context(), hurried)
						if held == nil {
							break
						}
						if !strings.Contains(waitsFor(held), tc.says) {
							t.Fatalf("it waits because %q, want what says %q", waitsFor(held), tc.says)
						}
						time.Sleep(time.Second)
					}
					least, most := time.Hour, time.Hour
					switch {
					case tc.after > 0:
						least, most = tc.after, tc.after
					case hurried:
						least, most = boxReadsWait, boxReadsWait+2*time.Second
					}
					if waited := time.Since(began); waited < least || waited > most {
						t.Errorf("the node, hurried: %v, waited %v for its boxes, want from %v to %v", hurried, waited, least, most)
					}
				})
			})
		}
	}
}

// ONLY A STOP WAITS FOR THE BOXES, one that is forced too: a restart leaves its jobs at work for the
// engine that follows in seconds, and forcing gets past what the fleet and the company need, and
// not past somebody's work.
//
// Mutation: have a restart wait; let forcing past the boxes; go by them alone, or not at all.
func TestOnlyAStopWaitsForWhatIsInItsBoxes(t *testing.T) {
	t.Parallel()
	works := []sandbox.HostedJob{atWork("ceo")}
	for name, tc := range map[string]struct {
		goes goesFor
		jobs []sandbox.HostedJob
		// beside is whether another node takes work.
		beside bool
		holds  string
	}{
		"a restart":                    {goes: goesFor{reason: coord.AwayRestart}, jobs: works, beside: true},
		"a stop":                       {goes: goesFor{reason: coord.AwayStop}, jobs: works, beside: true, holds: "still works"},
		"a forced stop":                {goes: goesFor{reason: coord.AwayStop, unjudged: true}, jobs: works, holds: "still works"},
		"a stop that waits for nobody": {goes: goesFor{reason: coord.AwayStop, unjudged: true, endsWork: true}, jobs: works},
		"a stop with nothing in them":  {goes: goesFor{reason: coord.AwayStop}, beside: true},
		"a stop of the only node":      {goes: goesFor{reason: coord.AwayStop}, holds: "no other node takes work"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.started(t, "node-a", nil)
				if tc.beside {
					f.started(t, "node-b", nil)
				}
				tc.goes.replaced = make(chan struct{})
				here := &boxesHere{jobs: slices.Clone(tc.jobs)}
				_, err := e.held(t.Context(), &tc.goes, here.waitsFor(nil, new([]string)))
				why, holds := whyHeld(err)
				if holds != (tc.holds != "") || !strings.Contains(why, tc.holds) {
					t.Errorf("the node is held by %q (%v), want by %q", why, holds, tc.holds)
				}
			})
		})
	}
}

// besideNodeA is node-a, which has roles and holds its presence, in a fleet whose other nodes hold
// theirs as others say, and whose record of the nodes away holds away.
func besideNodeA(t *testing.T, roles placement.RoleSet, others []placement.NodeProfile, away ...coord.NodeAway) *Engine {
	t.Helper()
	leases := coordmem.New()
	here := placement.NodeProfile{ID: "node-a", Roles: roles}
	for _, n := range append([]placement.NodeProfile{here}, others...) {
		if _, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(n.ID),
			coord.AcquireOptions{Owner: n.ID + ":0", TTL: time.Hour, Meta: n.Meta()}); err != nil {
			t.Fatal(err)
		}
	}
	return &Engine{id: "node-a", profile: here,
		backends: &Backends{Coord: leases, Fleet: recordsAway(t.Context(), t, away...)}}
}

// THE COMPANY GOES ON WITHOUT A NODE WHERE OTHERS THAT TAKE WORK DO EACH THING IT DOES, and what it
// would go on without is named. One that drains, starts or was killed does nothing, whatever its
// lease still says; and nobody misses what the company doesn't use.
//
// Mutation: count a node on its way down or up, or one that takes no agents, for one that does it;
// want one node to do everything; name a role nobody needs, or each that this one has.
func TestTheCompanyGoesOnWithoutANodeWhereOthersDoItsWork(t *testing.T) {
	t.Parallel()
	const (
		data, seats, workers, gitlet = placement.RoleData, placement.RoleSeats, placement.RoleWorkers, placement.RoleGitlet
	)
	runs := func(id string, roles ...placement.NodeRole) placement.NodeProfile {
		return placement.NodeProfile{ID: id, Roles: placement.Roles(roles...)}
	}
	withdrawn := runs("node-b", data, seats, workers)
	withdrawn.Withdrawn = true
	drained := isAway("node-b", coord.AwayDrained)
	drained.Reason = coord.AwayDrain
	for name, tc := range map[string]struct {
		has     []placement.NodeRole
		others  []placement.NodeProfile
		away    []coord.NodeAway
		company *Company
		needs   *RolesNeedNode
		why     string
	}{
		"another does it all":        {others: []placement.NodeProfile{runs("node-b", data, seats, workers)}},
		"two others do between them": {others: []placement.NodeProfile{runs("node-b", data, workers), runs("node-c", seats)}},
		"there is no other": {needs: &RolesNeedNode{Alone: true, Roles: []placement.NodeRole{data, seats, workers}},
			why: "no other node takes work"},
		"no other works the queue": {others: []placement.NodeProfile{runs("node-b", data, seats)},
			needs: &RolesNeedNode{Roles: []placement.NodeRole{workers}},
			why:   `no other node that takes work has the role "workers"`},
		"no other works the queue or runs agents": {others: []placement.NodeProfile{runs("node-b", data)},
			needs: &RolesNeedNode{Roles: []placement.NodeRole{seats, workers}},
			why:   `no other node that takes work has the roles "seats" or "workers"`},
		"the other takes no agents": {others: []placement.NodeProfile{withdrawn},
			needs: &RolesNeedNode{Roles: []placement.NodeRole{seats}},
			why:   `no other node that takes work has the role "seats"`},
		"the other was drained": {away: []coord.NodeAway{drained},
			needs: &RolesNeedNode{Alone: true, Roles: []placement.NodeRole{data, seats, workers}}, why: "no other node takes work"},
		"the other was killed, and starts": {others: []placement.NodeProfile{runs("node-b", data, seats, workers)},
			away:  []coord.NodeAway{isAway("node-b", coord.AwayStarting)},
			needs: &RolesNeedNode{Alone: true, Roles: []placement.NodeRole{data, seats, workers}}, why: "no other node takes work"},
		"only it hosts code, which the company has nowhere": {has: []placement.NodeRole{data, gitlet},
			others: []placement.NodeProfile{runs("node-b", data)}},
		"only it hosts the company's code": {has: []placement.NodeRole{data, gitlet},
			others:  []placement.NodeProfile{runs("node-b", data)},
			company: &Company{Config: &config.Company{Code: config.Code{Backend: config.CodeGitlet}}},
			needs:   &RolesNeedNode{Roles: []placement.NodeRole{gitlet}},
			why:     `no other node that takes work has the role "gitlet"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			has := tc.has
			if has == nil {
				has = []placement.NodeRole{data, seats, workers}
			}
			e := besideNodeA(t, placement.Roles(has...), tc.others, tc.away...)
			if tc.company != nil {
				e.epoch.current.Store(tc.company)
			}
			err := e.rolesSpare(t.Context(), false)
			if tc.needs == nil {
				if err != nil {
					t.Errorf("the company can't go on without the node: %v", err)
				}
				return
			}
			needs, is := errors.AsType[*RolesNeedNode](err)
			if !is || needs.Node != "node-a" || needs.Alone != tc.needs.Alone {
				t.Fatalf("answered %v, want that the company needs the node", err)
			}
			slices.Sort(needs.Roles)
			if !slices.Equal(needs.Roles, tc.needs.Roles) || needs.Why() != tc.why {
				t.Errorf("it needs %v: %s, want %v: %s", needs.Roles, needs.Why(), tc.needs.Roles, tc.why)
			}
		})
	}
}

// WHAT A NODE GOES WITHOUT FOR GOOD IS EACH ROLE THAT ITS REMOVAL GIVES UP, and no other that the company needs by the time it goes. No other
// stop goes without any, and a removal that can't be read may have given up none.
//
// Mutations: take one role given up for all of them; go without it for any stop; take a record that can't be read for one that gives up nothing.
func TestANodeGoesWithoutTheRolesThatItsRemovalGivesUp(t *testing.T) {
	t.Parallel()
	const data, seats, workers, gitlet = placement.RoleData, placement.RoleSeats, placement.RoleWorkers, placement.RoleGitlet
	for name, tc := range map[string]struct {
		gives  string
		stops  bool // and may come back
		unread bool
		needs  []placement.NodeRole
	}{
		"nothing given up":          {needs: []placement.NodeRole{gitlet, seats}},
		"one of two":                {gives: "gitlet", needs: []placement.NodeRole{seats}},
		"both":                      {gives: "gitlet,seats"},
		"both, by any other stop":   {gives: "gitlet,seats", stops: true, needs: []placement.NodeRole{gitlet, seats}},
		"both, which can't be read": {gives: "gitlet,seats", unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := besideNodeA(t, placement.Roles(data, seats, workers, gitlet), []placement.NodeProfile{{ID: "node-b", Roles: placement.Roles(data, workers)}})
			e.epoch.current.Store(&Company{Config: &config.Company{Code: config.Code{Backend: config.CodeGitlet}}})
			asksFor(t, e.backends.Fleet, func(is *coord.NodeRemoval) { is.WithoutRoles = tc.gives }, "node-a")
			if tc.unread {
				e.backends.Fleet = &removalStore{fleetStore: e.backends.Fleet.(*fleetStore), unread: errStoreDown}
			}
			err := e.rolesSpare(t.Context(), !tc.stops)
			if tc.unread {
				if !errors.Is(err, errStoreDown) {
					t.Errorf("it ends with %v, want what failed", err)
				}
				return
			}
			needs, is := errors.AsType[*RolesNeedNode](err)
			if is != (tc.needs != nil) || is && !slices.Equal(needs.Roles, tc.needs) || !is && err != nil {
				t.Errorf("the company needs it: %v, want for %v", err, tc.needs)
			}
		})
	}
}

// WHERE AN AGENT MAY RUN ONCE THIS NODE IS GONE IS READ OF THE NODES THAT TAKE WORK, by the company's
// placement of it and by what its work needs, and apart from whether one of them would start it now. One
// whose model is signed in on none of them goes nowhere, since it waits for this one, unless that is removed.
//
// Mutations, each red: count this node, or one that drains; leave out one that takes no agents now, or say
// that it would start one; go by the placement alone; let one go that waits for this node, or keep it for
// one that somebody removed.
func TestWhereElseAnAgentMayRun(t *testing.T) {
	t.Parallel()
	drained := isAway("node-d", coord.AwayDrained)
	drained.Reason = coord.AwayDrain
	codex, here, nowhere := placement.ProgramThing.Named("codex"), placement.SignInThing.Named("here"), placement.SignInThing.Named("nowhere")
	e := besideNodeA(t, nil, []placement.NodeProfile{{ID: "node-b", Lacks: []placement.Thing{codex, here, nowhere}},
		{ID: "node-c", Closed: true, Lacks: []placement.Thing{here, nowhere}}, {ID: "node-d"}}, drained)
	company := companyFor(t, `
name: Acme
roles:
  - {name: CEO, handle: ceo}
  - {name: Here, handle: here, placement: {node: node-a}}
  - {name: There, handle: there, placement: {node: node-b}}
  - {name: Shut, handle: shut, placement: {node: node-c}}
  - {name: Drained, handle: drained, placement: {node: node-d}}
  - {name: Coder, handle: coder}
  - {name: Signed in here, handle: signed}
  - {name: Signed in nowhere, handle: unsigned}
`)
	company.needs = map[string]placement.Needs{"coder": workIn(codex), "signed": workSignedBy(here),
		"unsigned": workSignedBy(nowhere)}
	e.epoch.current.Store(company)
	e.lacks.latest.Store(&seatLacks{of: company, lacks: []placement.Thing{nowhere}})
	elsewhere := func(when string, want map[string]bool) {
		t.Helper()
		if got, err := e.seatsElsewhere(t.Context()); err != nil || !maps.Equal(got, want) {
			t.Errorf("%s, another node may run, and would start: %v (%v), want %v", when, got, err, want)
		}
	}
	elsewhere("as node-a stops", map[string]bool{"ceo": true, "there": true, "shut": false, "coder": false})
	e.hearsRemoved([]coord.NodeRemoval{{Node: "node-a", Step: coord.RemovalStops}})
	elsewhere("as it is removed", map[string]bool{"ceo": true, "there": true, "shut": false, "coder": false, "signed": true,
		"unsigned": true})
	e.hearsRemoved([]coord.NodeRemoval{{Node: "node-a", Step: coord.RemovalReturns}})
	elsewhere("as somebody has it back", map[string]bool{"ceo": true, "there": true, "shut": false, "coder": false})
}

// A FLEET THAT CAN'T BE READ IS NO FLEET WITHOUT NODES: a stop is neither refused for want of
// another, nor let go as if one were there.
//
// Mutation: take what couldn't be read for none.
func TestAFleetThatCannotBeReadSparesNobody(t *testing.T) {
	t.Parallel()
	e := besideNodeA(t, nil, nil)
	e.backends.Coord = unlistedLeases{e.backends.Coord}
	err := e.rolesSpare(t.Context(), false)
	if _, needed := errors.AsType[*RolesNeedNode](err); needed || !errors.Is(err, errStoreDown) {
		t.Errorf("whether the company needs the node is answered %v, want what failed", err)
	}
	if elsewhere, err := e.seatsElsewhere(t.Context()); !errors.Is(err, errStoreDown) {
		t.Errorf("where its agents may run is answered %v (%v), want what failed", elsewhere, err)
	}
}
