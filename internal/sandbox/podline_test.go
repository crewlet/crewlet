package sandbox

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// podCell is a node's kubernetes cell whose namespace has room as a case sets it, each
// box between 500m and 1024 MiB, and 2000m and 4096 MiB.
type podCell struct {
	Provider
	mu    sync.Mutex
	left  podAmounts
	made  map[string]bool
	err   error
	reads int
}

func (p *podCell) podRoom(_ context.Context, claimed bool) (podRoom, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	room := podRoom{left: p.left, least: KubeSize{CPUMillicores: 500, MemoryMiB: 1024},
		most: KubeSize{CPUMillicores: 2000, MemoryMiB: 4096}}
	if claimed {
		room.made = maps.Clone(p.made)
	}
	return room, p.err
}

// has leaves the namespace room for pods more boxes, whatever they ask for.
func (p *podCell) has(pods int64) {
	left := leftOf(&coord.BoxQuota{})
	left[0] = pods
	p.set(func() { p.left = left })
}

// makes is turn's box made, and counted by the quota.
func (p *podCell) makes(turn string) { p.set(func() { p.made[turn] = true; p.left[0]-- }) }

func (p *podCell) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

func (p *podCell) read() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads
}

// podRun is what a run needs whose box is a pod, its agent's last boxes having used nothing
// that was read.
var podRun = RunRoom{Pod: true}

// podSeat is a seat whose runs' boxes are pods.
var podSeat = SeatStart{Needs: podRun}

// podLine is [lineRig]'s node, whose company has a kubernetes cell too, with room there
// for pods more boxes.
func podLine(t *testing.T, memory, pods int64, seats map[string]SeatStart) (*coordRig, *holdSpy, *podCell) {
	t.Helper()
	rig, holds := lineRig(t, memory, seats)
	cell := &podCell{made: map[string]bool{}}
	cell.has(pods)
	rig.coordinator.SetManager(&Manager{providers: map[Placement]Provider{Kubernetes: cell}})
	return rig, holds, cell
}

// A MESSAGE WHOSE RUN'S BOX HAS NO ROOM IN THE QUOTA WAITS FOR SOME, on a node that keeps
// none of its own too: the quota is read again every [podRoomEvery], since no other node
// says when a box of its own ended, and no more once nobody waits.
//
// Mutations, each red: read it again only as something on this node ends; hand the mail
// back whatever the quota says; go on reading with nobody waiting.
func TestAMessageWaitsUntilTheQuotaHasRoomForItsBox(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds, cell := podLine(t, 0, 0, map[string]SeatStart{"qa": podSeat})
		if claim, again := asks(t, rig, "qa", "w1", podRun); claim != nil || again {
			t.Fatalf("a run past the quota was given %v, had waited %v; want none, and its first wait", claim, again)
		}
		time.Sleep(podRoomEvery)
		if got := calledSeats(holds); len(got) != 0 {
			t.Fatalf("%v called on a full quota, want nobody", got)
		}
		cell.has(1)
		time.Sleep(podRoomEvery)
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Fatalf("%v called once the quota has room, want qa", got)
		}
		claim, _ := asks(t, rig, "qa", "w1", podRun)
		if claim == nil {
			t.Fatal("the called seat's message was given no room")
		}
		claim.Release()
		synctest.Wait()
		read := cell.read()
		time.Sleep(4 * podRoomEvery)
		if again := cell.read(); again != read {
			t.Errorf("the quota was read %d times with nobody waiting for it", again-read)
		}
	})
}

// THE QUOTA IS READ FOR WHO WAITS FOR IT ALONE, each reading being a call to the cluster:
// not for an agent that waits for the node's machine.
//
// Mutation: read it whoever waits.
func TestTheQuotaIsReadForWhoWaitsForItAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _, cell := podLine(t, 4, 9, map[string]SeatStart{"host": {}})
		runsIn(t, rig, "swe", "box-1", 3)
		if claim, _ := asksRoom(t, rig, "host", "w1", 3); claim != nil {
			t.Fatal("a run was given more than the machine has left")
		}
		for range 4 {
			rig.coordinator.kickRoomLine()
			time.Sleep(podRoomEvery)
		}
		if read := cell.read(); read != 0 {
			t.Errorf("the quota was read %d times for an agent that waits for the machine", read)
		}
	})
}

// AN AGENT HELD AS ITS MAIL WAITS FOR A POD IS CALLED SOON AFTER NOTHING HOLDS IT: a pause
// says nothing as it ends, so the line is looked at again while any mail waits in it, held
// or not, on a node where nothing else happens too.
//
// Mutation: look again only while an agent that could start waits, and it goes red.
func TestAnAgentHeldAsItsMailWaitsForAPodIsCalledOnceItIsNot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds, cell := podLine(t, 0, 0, map[string]SeatStart{"qa": podSeat})
		asks(t, rig, "qa", "w1", podRun)
		rig.line.changes("qa", SeatStart{Needs: podRun, Held: true})
		cell.has(1)
		time.Sleep(4 * podRoomEvery)
		if got := calledSeats(holds); len(got) != 0 {
			t.Fatalf("%v called while a person paused it, want nobody", got)
		}
		rig.line.changes("qa", podSeat)
		time.Sleep(podRoomEvery)
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Errorf("%v called once its pause was over, want qa", got)
		}
	})
}

// A TURN'S BOX COUNTS ONCE AGAINST ITS NAMESPACE: by the turn's claim until the quota has
// counted the pod, and by the quota from then. A turn that made none gives its room back,
// and the next in line has it at once.
//
// Mutations, each red: count no claim; count one beside its pod; tell the line nothing as
// a claim is given back.
func TestATurnsBoxCountsOnceAgainstItsNamespace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds, cell := podLine(t, 4, 2, map[string]SeatStart{"swe": podSeat, "qa": podSeat, "pm": podSeat, "ops": podSeat})
		swe, _ := asks(t, rig, "swe", "w1", podRun)
		qa, _ := asks(t, rig, "qa", "w2", podRun)
		swe.Bind("t-swe")
		qa.Bind("t-qa")
		if pm, _ := asks(t, rig, "pm", "w3", podRun); swe == nil || qa == nil || pm != nil {
			t.Fatalf("with room for two, three were given %v, %v and %v", swe, qa, pm)
		}
		cell.makes("t-swe")
		time.Sleep(podRoomEvery)
		if got := calledSeats(holds); len(got) != 0 {
			t.Fatalf("%v called with one box made and one to come, want nobody", got)
		}
		cell.set(func() { cell.left[0]++ })
		time.Sleep(podRoomEvery)
		if got := calledSeats(holds); !slices.Equal(got, []string{"pm"}) {
			t.Fatalf("%v called with room for one beside both, want pm", got)
		}
		if pm, _ := asks(t, rig, "pm", "w3", podRun); pm == nil {
			t.Fatal("the called seat's message was given no room")
		}
		if ops, _ := asks(t, rig, "ops", "w4", podRun); ops != nil {
			t.Fatal("a box was given the room of those to come")
		}
		synctest.Wait()
		qa.Release()
		if got := calledSeats(holds); !slices.Equal(got, []string{"ops"}) {
			t.Errorf("%v called as a turn ended without its box, want ops at once", got)
		}
	})
}

// A BOX IS GIVEN THE ROOM IT WILL ASK FOR, as its create asks (ADR-0194): its agent's
// learned size where the quota has that left beside the boxes before it in line, else the
// least any starts at. One not even that fits waits, and what is short is said.
//
// Mutations, each red: give the least size whatever was learned, or the learned whatever is
// left; judge a box as if none were before it; say what it asks for as what is short.
func TestABoxIsGivenTheRoomItWillAskFor(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	learned := RunRoom{Pod: true, Used: coord.BoxUse{CPUMillicores: 1200, MemoryMiB: 3000}}
	least, full := podAmounts{1, 500, 1024 * mib, 2000, 4096 * mib}, podAmounts{1, 1400, 3456 * mib, 2000, 4096 * mib}
	for name, tc := range map[string]struct {
		cores int64
		ahead []RunRoom
		want  podAmounts
		short string
	}{
		"room for the learned size":      {cores: 1400, want: full},
		"room for the least alone":       {cores: 1399, want: least},
		"room for neither":               {cores: 499, short: "0.001 in requests.cpu"},
		"one ahead leaves the least":     {cores: 1900, ahead: []RunRoom{learned}, want: least},
		"one ahead leaves the learned":   {cores: 2800, ahead: []RunRoom{learned}, want: full},
		"one ahead takes the least only": {cores: 1000, ahead: []RunRoom{learned}, want: least},
		"one ahead leaves nothing":       {cores: 900, ahead: []RunRoom{learned}, short: "0.1 in requests.cpu"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			room, _ := (&podCell{left: podAmounts{9, tc.cores, math.MaxInt64, math.MaxInt64, math.MaxInt64}}).
				podRoom(t.Context(), false)
			box, lacks := room.lacks(turnRoom{needs: learned, beside: tc.ahead})
			if lacks.String() != tc.short || tc.short == "" && box != tc.want {
				t.Errorf("a box is given %v and lacks %q, want %v and %q", box, lacks, tc.want, tc.short)
			}
		})
	}
}

// NEITHER PLACE'S LINE HOLDS THE OTHER BACK: a message whose run waits for the machine is
// no bar to one whose box is a pod, whichever came first, nor the other way round.
//
// Mutation: judge one place's line with the other's mail in it, and it goes red.
func TestTheMachinesLineAndTheQuotasDoNotHoldEachOtherBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds, cell := podLine(t, 4, 0, map[string]SeatStart{"swe": {}, "host": {}, "pod": podSeat})
		runsIn(t, rig, "swe", "box-1", 3)
		asksRoom(t, rig, "host", "w1", 3)
		later(rig, time.Minute)
		asks(t, rig, "pod", "w2", podRun)
		if got := calledSeats(holds); len(got) != 0 {
			t.Fatalf("%v called with room in neither place, want nobody", got)
		}
		cell.has(1)
		time.Sleep(podRoomEvery)
		if got := calledSeats(holds); !slices.Equal(got, []string{"pod"}) {
			t.Fatalf("%v called with room in the quota alone, want pod", got)
		}
		cell.has(0)
		asks(t, rig, "pod", "w2", podRun)
		runOver(rig, "swe", "box-1")
		if got := calledSeats(holds); !slices.Equal(got, []string{"host"}) {
			t.Fatalf("%v called with room on the machine alone, want host", got)
		}
	})
}

// AN AGENT WITH A RUN GOING LEAVES THE QUOTA ROOM FOR AN IDLE ONE OF THE NODE, whose box
// would be a pod too: one box at the least size, which any may start at.
//
// Mutations, each red: leave no box; leave one whoever is idle, or nobody.
func TestAnAgentWithARunLeavesTheQuotaABoxForAnIdleOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		qa    SeatStart
		pods  int64
		asker string
		given bool
	}{
		"the last box is an idle agent's":    {qa: podSeat, pods: 1, asker: "swe"},
		"a box for each":                     {qa: podSeat, pods: 2, asker: "swe", given: true},
		"the idle agent is paused":           {qa: SeatStart{Needs: podRun, Held: true}, pods: 1, asker: "swe", given: true},
		"the idle agent's box is no pod":     {qa: SeatStart{Needs: hostRoom(1)}, pods: 1, asker: "swe", given: true},
		"an idle agent asks for the last":    {qa: podSeat, pods: 1, asker: "pm", given: true},
		"an idle agent, and no box for any":  {qa: podSeat, asker: "pm"},
		"with a run going, and none for any": {qa: podSeat, asker: "swe"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig, _, _ := podLine(t, 10, tc.pods, map[string]SeatStart{"swe": {}, "pm": {}, "qa": tc.qa})
				runsIn(t, rig, "swe", "box-1", 1)
				if got := toldRoom(t, rig, tc.asker, podRun); got != tc.given {
					t.Errorf("%s is told it has room: %v, want %v", tc.asker, got, tc.given)
				}
				if claim, _ := asks(t, rig, tc.asker, "w1", podRun); (claim != nil) != tc.given {
					t.Errorf("%s was given %v, want room given: %v", tc.asker, claim, tc.given)
				}
			})
		})
	}
}

// A QUOTA THAT COULD NOT BE READ IS NO FULL ONE: who asks is told so, and stands in no
// line for it; and mail already waiting keeps its place, called by nobody, until it can be
// read again. NEWER MAIL OF ITS AGENT JOINS IT THERE, since its turn would answer the newer
// message before the older one. Mail that waited and was called asks as any other does.
//
// Mutations, each red: take the error for a full quota; call the line on one; reserve a
// meet's slot on one; start an agent's newer mail before its older; have mail that was
// called wait again.
func TestAQuotaThatCouldNotBeReadIsNoFullOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds, cell := podLine(t, 4, 0, map[string]SeatStart{"swe": podSeat, "qa": podSeat})
		asks(t, rig, "qa", "w1", podRun)
		synctest.Wait()
		away := errors.New("the API server is away")
		cell.set(func() { cell.err = away })
		c := rig.coordinator
		if claim, again, err := c.ClaimRoom(t.Context(), RoomAsk{Handle: "swe", Wakes: []string{"w2"},
			Needs: podRun}); claim != nil || again || !errors.Is(err, away) || errors.Is(err, ErrNoRoom) {
			t.Errorf("a turn asking an unread quota = %v, %v, %v, want its error alone", claim, again, err)
		}
		if room, err := c.HasRoom(t.Context(), "swe", "", podRun); room || !errors.Is(err, away) {
			t.Errorf("whether an unread quota has room = %v, %v, want its error", room, err)
		}
		if id, err := c.ClaimMeet(t.Context(), MeetAsk{Handle: "swe", Conversation: "c", Meet: uuid.New(),
			Needs: podRun}); id != uuid.Nil || !errors.Is(err, away) || c.SeatCount("swe").Reserved != 0 {
			t.Errorf("a meet's turn on an unread quota = %v, %v with %+v held, want its error and no slot", id, err,
				c.SeatCount("swe"))
		}
		if waits := c.PodWaits(); waits.Agents != 1 || waits.Seat != "qa" {
			t.Errorf("%+v wait, want qa alone", waits)
		}
		if claim, again := asks(t, rig, "qa", "w3", podRun); claim != nil || again {
			t.Errorf("newer mail of an agent in line was given %v, had waited %v; want it to join the older", claim, again)
		}
		time.Sleep(4 * podRoomEvery)
		if got := calledSeats(holds); len(got) != 0 {
			t.Fatalf("%v called on an unread quota, want nobody", got)
		}
		cell.has(1)
		cell.set(func() { cell.err = nil })
		time.Sleep(podRoomEvery)
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Errorf("%v called once the quota was read, want qa", got)
		}
		cell.set(func() { cell.err = away })
		if claim, _, err := c.ClaimRoom(t.Context(), RoomAsk{Handle: "qa", Wakes: []string{"w1", "w3"},
			Needs: podRun}); claim != nil || !errors.Is(err, away) || c.PodWaits() != (RoomWaits{}) {
			t.Errorf("mail called as the quota went unread = %v, %v with %+v waiting, want its error and nobody", claim, err,
				c.PodWaits())
		}
	})
}

// A MESSAGE WHOSE BOX THE QUOTA REFUSED KEEPS THE PLACE IT HAD: another node's box took
// its room between the reading and the create, and those that came after it wait behind
// it still. A run on the node's machine has its room for good, so a launch that failed
// there leaves nothing in line.
//
// Mutations, each red: keep no place; keep one dated from the refusal; keep one for a run
// on the machine.
func TestAMessageWhoseBoxTheQuotaRefusedKeepsItsPlace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds, cell := podLine(t, 4, 0, map[string]SeatStart{"qa": podSeat, "pm": podSeat, "host": {Needs: hostRoom(1)}})
		c, began := rig.coordinator, rig.now
		asks(t, rig, "qa", "w1", podRun)
		later(rig, time.Minute)
		cell.has(1)
		qa, _ := asks(t, rig, "qa", "w1", podRun)
		cell.has(0)
		asks(t, rig, "pm", "w2", podRun)
		later(rig, time.Minute)
		qa.KeepPlace()
		qa.Release()
		if waits := c.PodWaits(); waits.Agents != 2 || waits.Seat != "qa" || !waits.Since.Equal(began) {
			t.Fatalf("once its box was refused %+v wait, want two, qa's since %s", waits, began)
		}
		calledSeats(holds)
		cell.has(1)
		time.Sleep(podRoomEvery)
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Errorf("%v called with room for one, want the message that was refused", got)
		}

		runsIn(t, rig, "swe", "box-1", 4)
		if claim, _ := asksRoom(t, rig, "host", "w3", 1); claim != nil {
			t.Fatal("a run was given more than the machine has left")
		}
		runOver(rig, "swe", "box-1")
		host, _ := asksRoom(t, rig, "host", "w3", 1)
		host.KeepPlace()
		host.Release()
		if waits := c.RoomWaits(); waits != (RoomWaits{}) {
			t.Errorf("a run that had its room on the machine left %+v waiting", waits)
		}
	})
}

// A TURN GIVEN A POD'S ROOM WHOSE LAUNCH IS MADE ON THE MACHINE GIVES IT BACK FIRST: its
// company moved its boxes in between, and the launch may wait there while another agent
// waits for that very room. One whose box is a pod keeps it until the quota counts the pod.
//
// Mutations, each red: hold it while the launch waits; give it back wherever the box is.
func TestALaunchOnTheMachineGivesAPodsRoomBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cell   Placement
		called []string
	}{
		"on the machine": {cell: Container, called: []string{"qa"}},
		"in a pod":       {cell: Kubernetes},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig, holds, _ := podLine(t, 4, 1, map[string]SeatStart{"swe": podSeat, "qa": podSeat, "host": {}})
				runsIn(t, rig, "host", "box-1", 4)
				swe, _ := asks(t, rig, "swe", "w1", podRun)
				swe.Bind("t-swe")
				if qa, _ := asks(t, rig, "qa", "w2", podRun); swe == nil || qa != nil {
					t.Fatalf("the premise: with room for one, swe was given %v and qa %v", swe, qa)
				}
				req := launchReq("t-swe")
				if req.Spec.Placement = tc.cell; tc.cell != Kubernetes {
					req.BoxRoom = memoryRoom(4)
				}
				ctx, cancel := context.WithCancel(t.Context())
				var launching sync.WaitGroup
				launching.Go(func() {
					room, _ := rig.coordinator.admitBox(ctx, req)
					room.Release()
				})
				time.Sleep(podRoomEvery)
				if got := calledSeats(holds); !slices.Equal(got, tc.called) {
					t.Errorf("%v called with the launch %s, want %v", got, name, tc.called)
				}
				cancel()
				launching.Wait()
			})
		})
	}
}

// A SEAT WHOSE BOXES ARE MADE ELSEWHERE since its mail asked stands in the line of where
// they are made now, and one whose company makes no pods any more waits for no quota.
//
// Mutations, each red: leave it in the line it asked in; take a cell that is gone for a
// full quota.
func TestASeatWhoseBoxesMovedWaitsWhereTheyAreMade(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		asked, now RunRoom
		moves      func(rig *coordRig, cell *podCell)
	}{
		"to the machine, which has room": {asked: podRun, now: hostRoom(1)},
		"to the quota, which has room": {asked: hostRoom(3), now: podRun,
			moves: func(_ *coordRig, cell *podCell) { cell.has(1) }},
		"off a cell the company dropped": {asked: podRun, now: podRun, moves: func(rig *coordRig, _ *podCell) {
			rig.coordinator.SetManager(&Manager{providers: map[Placement]Provider{}})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig, holds, cell := podLine(t, 4, 0, map[string]SeatStart{"swe": {}, "qa": {Needs: tc.asked}})
				runsIn(t, rig, "swe", "box-1", 3)
				asks(t, rig, "qa", "w1", tc.asked)
				time.Sleep(podRoomEvery)
				if got := calledSeats(holds); len(got) != 0 {
					t.Fatalf("%v called where there is no room, want nobody", got)
				}
				rig.line.changes("qa", SeatStart{Needs: tc.now})
				if tc.moves != nil {
					tc.moves(rig, cell)
				}
				rig.coordinator.kickRoomLine()
				if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
					t.Errorf("%v called once its boxes are made where there is room, want qa", got)
				}
			})
		})
	}
}

// WHO WAITS FOR THE QUOTA IS COUNTED APART FROM WHO WAITS FOR THE NODE, by agent and from
// its oldest message, with what the quota lacks for the first; an agent with a run going
// is at work and not counted.
//
// Mutations, each red: count the machine's waits with the quota's, or the other way round;
// count an agent with a run; say what the quota lacked at a wait that is over.
func TestAnAgentWaitingForTheQuotaIsCountedApart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _, _ := podLine(t, 4, 0, map[string]SeatStart{"swe": podSeat, "qa": podSeat, "pm": podSeat, "host": {}})
		c := rig.coordinator
		runsIn(t, rig, "swe", "box-1", 3)
		asks(t, rig, "swe", "w0", podRun)
		later(rig, time.Minute)
		began := rig.now
		for _, ask := range [][2]string{{"qa", "w1"}, {"pm", "w2"}, {"qa", "w3"}} {
			asks(t, rig, ask[0], ask[1], podRun)
			later(rig, time.Minute)
		}
		asksRoom(t, rig, "host", "w4", 3)
		synctest.Wait()
		if got, want := c.PodWaits(), (RoomWaits{Agents: 2, Seat: "qa", Since: began,
			QuotaShort: "1 in pods"}); got != want {
			t.Errorf("two idle agents waiting for the quota read %+v, want %+v", got, want)
		}
		if got := c.RoomWaits(); got.Agents != 1 || got.Seat != "host" || got.QuotaShort != "" {
			t.Errorf("one waiting for the node reads %+v, want host alone", got)
		}
		for _, gone := range [][2]string{{"qa", "w1"}, {"pm", "w2"}, {"qa", "w3"}} {
			c.LeaveRoomLine(gone[0], []string{gone[1]})
		}
		if got := c.PodWaits(); got != (RoomWaits{}) {
			t.Errorf("once no idle agent waits, on a quota as full, it reads %+v", got)
		}
	})
}

// A MEET'S TURN WHOSE BOX IS A POD TAKES ITS ROOM WITH ITS SLOT, OR SAYS THERE IS NONE, and
// holds it until its start ends.
//
// Mutations, each red: claim a slot on a full quota; count nothing of the quota for it.
func TestAMeetsTurnTakesTheQuotasRoomWithItsSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _, cell := podLine(t, 4, 0, map[string]SeatStart{"swe": podSeat, "qa": podSeat})
		c := rig.coordinator
		ask := MeetAsk{Handle: "swe", Conversation: "c", Meet: uuid.New(), Needs: podRun}
		if id, err := c.ClaimMeet(t.Context(), ask); !errors.Is(err, ErrNoRoom) || id != uuid.Nil ||
			c.SeatCount("swe").Reserved != 0 {
			t.Fatalf("a meet's turn on a full quota = %v, %v with %+v held, want no room and no slot", id, err,
				c.SeatCount("swe"))
		}
		cell.has(1)
		id, err := c.ClaimMeet(t.Context(), ask)
		if err != nil {
			t.Fatal(err)
		}
		if toldRoom(t, rig, "qa", podRun) {
			t.Error("the box of a meet's turn to come is another's")
		}
		c.ReleaseMeetClaim(id)
		if !toldRoom(t, rig, "qa", podRun) {
			t.Error("a claim given back still holds its box's room")
		}
	})
}

// waitedPods keeps each wait for a pod's room the budget was told of.
type waitedPods struct{ waits []time.Duration }

func (w *waitedPods) BoxWaited(bool, time.Duration)  {}
func (w *waitedPods) BoxHeld(BoxRoom)                {}
func (w *waitedPods) BoxCorrected(int64)             {}
func (w *waitedPods) PodWaited(waited time.Duration) { w.waits = append(w.waits, waited) }

// EACH TURN'S WAIT FOR THE QUOTA IS MEASURED ONCE, from its message's first ask to its room
// given, none for one given at once.
//
// Mutations, each red: measure from the last ask; measure nothing.
func TestATurnsWaitForTheQuotaIsMeasured(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _, cell := podLine(t, 4, 0, map[string]SeatStart{"swe": podSeat, "qa": podSeat})
		told := &waitedPods{}
		rig.coordinator.boxBudget.meter = told
		asks(t, rig, "qa", "w1", podRun)
		later(rig, time.Minute)
		asks(t, rig, "qa", "w1", podRun)
		later(rig, time.Minute)
		cell.has(2)
		asks(t, rig, "qa", "w1", podRun)
		asks(t, rig, "swe", "w2", podRun)
		if want := []time.Duration{2 * time.Minute, 0}; !slices.Equal(told.waits, want) {
			t.Errorf("the waits measured are %v, want %v", told.waits, want)
		}
	})
}
