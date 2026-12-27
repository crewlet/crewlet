package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// slowReads has every collection on the rig's runner wait for a word on next,
// and counts them and the most made at once.
type slowReads struct {
	next chan struct{}

	mu               sync.Mutex
	made, now, atMax int
}

func readSlowly(rig *coordRig) *slowReads {
	s := &slowReads{next: make(chan struct{})}
	rig.runner.CollectFunc = func(ctx context.Context) error {
		s.mu.Lock()
		s.made++
		s.now++
		s.atMax = max(s.atMax, s.now)
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.now--
		}()
		select {
		case <-s.next:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s
}

func (s *slowReads) counts() (made, atMax int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.made, s.atMax
}

// hostedRead is one read of a job's box, made on the box's host, and its end.
type hostedRead struct {
	name string
	make func(ctx context.Context) (Result, error)
	got  Result
	err  error
	over bool
}

// A JOB'S BOX IS READ BY ONE READ AT A TIME, a peer's or the host's own, and the
// second loses nothing: it waits for the first and reads the box itself, so an
// asker that gave up on a cut link and asks again gets the whole account. So does
// the host, handed the seat back while it still reads for a peer. Another job's
// box is read meanwhile.
//
// Mutations, each red: read without waiting on either path; hold every job's
// reads to one; refuse the second read, or hand it nothing.
func TestAJobsBoxIsReadByOneReadAtATime(t *testing.T) {
	t.Parallel()
	for name, kinds := range map[string][2]string{
		"a peer's, asked again":       {"peer", "peer"},
		"a peer's, then the host's":   {"peer", "host"},
		"the host's, then a peer's":   {"host", "peer"},
		"a peer's, then a lost run's": {"peer", "loss"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newCoordRig(t)
				rig.coordinator.node = "node-a"
				rig.runner.Finish(Result{Success: true, Text: "the account"})
				reads := readSlowly(rig)
				claimed := func(turn string) PendingRun {
					run := rig.launchedBy(turn, "node-a")
					got, won, err := rig.pending.ClaimForResume(t.Context(), turn, CompletionTail(run.LaunchID), rigLease)
					if err != nil || !won {
						t.Fatalf("ClaimForResume = %v, %v", won, err)
					}
					return got
				}
				run, other := claimed("t1"), claimed("t2")
				read := func(kind string, run PendingRun) *hostedRead {
					r := &hostedRead{name: kind, make: func(ctx context.Context) (Result, error) {
						switch kind {
						case "peer":
							got, _, err := rig.coordinator.ReadHostedBox(ctx, run.TurnID, run.LaunchID, run.SandboxID,
								BoxReadCollect, false)
							return got, err
						case "loss":
							done, err := rig.coordinator.readAlone(ctx, run)
							if err == nil {
								done()
							}
							return Result{Text: "the account"}, err
						}
						got, _, err := rig.coordinator.boxResult(ctx, run, BoxReadCollect, true)
						return got, err
					}}
					go func() {
						r.got, r.err = r.make(t.Context())
						r.over = true
					}()
					synctest.Wait()
					return r
				}

				first, second := read(kinds[0], run), read(kinds[1], run)
				if made, _ := reads.counts(); made != 1 || second.over {
					t.Fatalf("%d reads of one box under way, the second over %v; want the second waiting", made, second.over)
				}
				beside := read("peer", other)
				if made, _ := reads.counts(); made != 2 {
					t.Fatalf("%d reads made, want the other job's beside the first", made)
				}
				close(reads.next)
				synctest.Wait()
				for _, r := range []*hostedRead{first, second, beside} {
					if !r.over || r.err != nil || r.got.Text != "the account" {
						t.Errorf("the %s's read ended %v with %q, %v; want the whole account", r.name, r.over, r.got.Text, r.err)
					}
				}
				if _, most := reads.counts(); most != 2 {
					t.Errorf("%d reads at once, want one a job", most)
				}
				if n := len(rig.coordinator.jobReads.reading); n != 0 {
					t.Errorf("%d reads are still held, want none", n)
				}
			})
		})
	}
}

// ONE READ OF A JOB WAITS BEHIND THE ONE UNDER WAY, THE NEWEST: only one claim
// of a run stands, so an older one's asker has gone. The one sent away, and one
// whose time ran out waiting, made no read, which its asker hears as a busy host
// and never as a failure of the box.
//
// Mutations, each red: let every read wait; send the newer one away; answer the
// one sent away as a read that failed.
func TestOneReadOfAJobWaitsBehindTheOneUnderWay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newCoordRig(t)
		rig.coordinator.node = "node-a"
		rig.runner.Finish(Result{Success: true, Text: "the account"})
		reads := readSlowly(rig)
		run := rig.launchedBy("t1", "node-a")
		if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(run.LaunchID), rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
		ask := func(ctx context.Context) <-chan BoxReadReply {
			reply := make(chan BoxReadReply, 1)
			go func() {
				reply <- AnswerBoxRead(ctx, rig.coordinator, BoxReadRequest{ID: "r", Node: "node-a", TurnID: "t1",
					LaunchID: run.LaunchID, SandboxID: run.SandboxID, Read: BoxReadCollect})
			}()
			synctest.Wait()
			return reply
		}
		first, older := ask(t.Context()), ask(t.Context())
		short, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		newer := ask(short)
		if reply := <-older; !reply.Busy || !errors.Is(reply.Err(), ErrBoxHostBusy) {
			t.Errorf("the older waiting read is answered %+v, want a busy host", reply)
		}
		if reply := <-newer; !reply.Busy { // its minute runs out with the first still reading
			t.Errorf("the read whose time ran out waiting is answered %+v, want a busy host", reply)
		}
		last := ask(t.Context())
		close(reads.next)
		for name, reply := range map[string]<-chan BoxReadReply{"first": first, "last": last} {
			if got := <-reply; got.Result == nil || got.Result.Text != "the account" {
				t.Errorf("the %s read is answered %+v, want the account", name, got)
			}
		}
		if made, most := reads.counts(); made != 2 || most != 1 {
			t.Errorf("%d reads made, %d at once; want the first's and the last's, one by one", made, most)
		}
	})
}

// waitsForHost is a host that answers no read before its ask ends.
type waitsForHost struct{ asked chan BoxRead }

func (h waitsForHost) ReadBox(ctx context.Context, _ PendingRun, read BoxRead) (Result, bool, error) {
	h.asked <- read
	<-ctx.Done()
	return Result{}, false, fmt.Errorf("%w: node-a: %w", ErrBoxHostSilent, ctx.Err())
}

// A DRAINING NODE WAITS FOR NO PEER'S READ SOMEBODY ASKS FOR AGAIN: a collection waiting on another
// node's host hands its claim back at once, uncounted and no word of that host,
// whether the drain began before it or during it. A lost run's read, which no
// drain waits for, goes on.
//
// Mutations, each red: leave the ask waiting; count it a failed collection; read
// it as the host's silence; cut the loss's read too.
func TestADrainingNodeWaitsForNoPeersRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newCoordRig(t)
		host := waitsForHost{asked: make(chan BoxRead, 4)}
		rig.onNode(t, "node-b", host, nil)
		rig.launchedBy("t1", "node-a")
		payload, ev := rig.completion("t1")
		collected := make(chan error, 1)
		go func() { collected <- rig.coordinator.OnCompleted(t.Context(), payload, ev) }()
		<-host.asked

		run := rig.get("t1")
		lossCtx, endLoss := context.WithCancel(t.Context())
		lost := make(chan error, 1)
		go func() {
			_, _, err := rig.coordinator.askPeer(lossCtx, run, BoxReadLoss, false)
			lost <- err
		}()
		<-host.asked

		began := time.Now()
		rig.coordinator.LeavePeerReads()
		if err := <-collected; err != nil {
			t.Errorf("the collection cut by the drain = %v, want its claim handed back", err)
		}
		if got := rig.get("t1"); got.Status != StatusRunning || got.Launch.CollectFailures != 0 {
			t.Errorf("the run is %s with %d failed collections, want it back as it was", got.Status, got.Launch.CollectFailures)
		}
		if _, _, err := rig.coordinator.askPeer(t.Context(), rig.get("t1"), BoxReadCollect, true); !errors.Is(err, ErrBoxNotAsked) ||
			!errors.Is(err, errLeavingReads) {
			t.Errorf("a read asked of a peer while draining = %v, want one this node did not ask", err)
		}
		if waited := time.Since(began); waited != 0 {
			t.Errorf("the drain waited %v for a peer's read, want none", waited)
		}
		synctest.Wait()
		select {
		case err := <-lost:
			t.Errorf("the lost run's read was cut by the drain: %v", err)
		default:
		}
		endLoss()
		<-lost
	})
}

// slowHost is a host that reads for as long as reading takes, then answers with result.
type slowHost struct {
	result  Result
	asked   chan BoxRead
	reading func(ctx context.Context) error
}

func (h slowHost) ReadBox(ctx context.Context, _ PendingRun, read BoxRead) (Result, bool, error) {
	h.asked <- read
	if err := h.reading(ctx); err != nil {
		return Result{}, false, fmt.Errorf("%w: node-a: %w", ErrBoxHostSilent, err)
	}
	return h.result, false, nil
}

// A RELAUNCH'S FRAME READS ITS LAST JOB'S PASSES THROUGH A DRAIN: nobody asks for them
// again, and the drain waits for the frame, so a read cut would hold both until the
// passes were given up, their spend uncharged. Another node's host is asked once,
// whenever the drain begins, and the turn goes on in a new job.
//
// Mutation: cut the frame's read as a claim's is, and both draining cases go red.
func TestADrainingNodesRelaunchReadsAPeersPassesOnce(t *testing.T) {
	t.Parallel()
	for name, drainAt := range map[string]time.Duration{
		"not draining": 0, "draining already": -1, "draining while it is asked": time.Second,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// THE BUBBLE'S TIME: a frame that never gets its answer ends here.
				ctx, end := context.WithTimeout(t.Context(), 10*time.Minute)
				defer end()
				rig := newCoordRig(t)
				host := slowHost{asked: make(chan BoxRead, 1000),
					result: Result{Success: true, Text: "fixed it", InputTokens: 40, OutputTokens: 2},
					reading: func(ctx context.Context) error {
						select {
						case <-time.After(3 * time.Second):
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					}}
				rig.onNode(t, "node-b", host, nil)
				run := rig.launchedBy("t1", "node-a")
				inPassesOver(t, rig, run)

				began := time.Now()
				switch {
				case drainAt < 0:
					rig.coordinator.LeavePeerReads()
				case drainAt > 0: // the host is still reading by then
					defer time.AfterFunc(drainAt, rig.coordinator.LeavePeerReads).Stop()
				}
				rig.coordinator.frameBegins("t1")
				again, err := rig.coordinator.Launch(ctx, rig.manager, launchReq("t1"))
				rig.coordinator.frameEnds("t1")
				if err != nil || again.LaunchID == run.LaunchID {
					t.Fatalf("the relaunch = %+v, %v after %d asks; want a new job", again, err, len(host.asked))
				}
				if waited := time.Since(began); len(host.asked) != 1 || waited > time.Minute {
					t.Errorf("the host was asked %d times in %v, want its passes read once", len(host.asked), waited)
				}
				if read := <-host.asked; read != BoxReadPasses {
					t.Errorf("the host was asked for %q, want the passes", read)
				}
				if got := rig.accountant.total(); got != 42 {
					t.Errorf("the passes' job was charged %d, want its 42 tokens", got)
				}
			})
		})
	}
}

// A RELAUNCH'S FRAME ASKS A SILENT HOST AGAIN AT THE PACE OF A CHECK, every
// [silentHostTick] until the host grace is over: sixty-one asks for the passes, not one
// every two seconds. The turn then goes on in a new job.
//
// Mutation: ask again on the capture tick whatever the host said, and it asks hundreds
// of times.
func TestARelaunchAsksASilentHostAtACheckPace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, end := context.WithTimeout(t.Context(), time.Hour)
		defer end()
		rig := newCoordRig(t)
		asks := &boxAsks{err: errHostSilent}
		rig.onNode(t, "node-b", asks, nil)
		began, start := time.Now(), rig.now
		rig.coordinator.now = func() time.Time { return start.Add(time.Since(began)) }
		run := rig.launchedBy("t1", "node-a")
		inPassesOver(t, rig, run)
		rig.coordinator.frameBegins("t1")
		again, err := rig.coordinator.Launch(ctx, rig.manager, launchReq("t1"))
		rig.coordinator.frameEnds("t1")
		if err != nil || again.LaunchID == run.LaunchID {
			t.Fatalf("the relaunch = %+v, %v after %d asks; want a new job", again, err, len(asks.reads()))
		}
		if got, want := len(asks.reads()), int(DefaultHostGrace/silentHostTick)+1; got != want {
			t.Errorf("the silent host was asked %d times, want %d", got, want)
		}
	})
}

// inPassesOver moves run on to its turn's resume with its harness's passes over and
// not collected, as a relaunch's frame finds them.
func inPassesOver(t *testing.T, rig *coordRig, run PendingRun) {
	t.Helper()
	ctx := t.Context()
	if _, won, err := rig.pending.MarkFinishing(ctx, run.TurnID, run.LaunchID, []HarnessPass{PassMemory},
		5*time.Minute); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	if _, won, err := rig.pending.ClaimForResume(ctx, run.TurnID, CompletionTail(run.LaunchID), rigLease); err != nil ||
		!won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	if won, err := rig.pending.EndPasses(ctx, run.TurnID, run.LaunchID, PassDone, "ended"); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	rig.coordinator.syncSeat(ctx, "swe")
}

// A LOST RUN'S SILENT HOST IS ASKED AGAIN UNTIL THE HOST GRACE IS OVER, as a
// stop's is: the reclaim behind the read deletes the session, and a link cut for
// a minute is no host gone.
//
// Mutations, each red: give the session up at the first silence; ask for ever.
func TestALostRunsSilentHostIsAskedAgainUntilItsGrace(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		asks := &boxAsks{err: fmt.Errorf("%w: node-a", ErrBoxHostSilent)}
		told := &nudges{}
		rig.onNode(t, "node-b", asks, told)
		launched := rig.launchedBy("t1", "node-a")
		rig.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		released := func() bool {
			return slices.ContainsFunc(told.all(), func(n Nudge) bool { return n.Why == NudgeReleased })
		}
		rig.coordinator.finish(t.Context(), rig.get("t1"), ending{fence: fenceOf(launched),
			note: &failureNote{reason: "engine_restarted", detail: "the engine that ran the job restarted"}})
		rig.fireRetries() // the ending's own frame asks no other node
		rig.fireRetries()
		if got := asks.reads(); len(got) < 2 || got[len(got)-1] != BoxReadLoss {
			t.Fatalf("the silent host was asked %v, want its last read asked again", got)
		}
		if _, found, _ := rig.pending.Get(t.Context(), "t1"); !found || released() {
			t.Fatalf("the run is kept %v and its box released %v with its host silent a moment", found, released())
		}
		rig.now = rig.now.Add(DefaultHostGrace)
		rig.fireRetries()
		rig.fireRetries()
		if _, found, _ := rig.pending.Get(t.Context(), "t1"); found || !released() {
			t.Errorf("the run is kept %v and its box released %v past the host grace, want it given up", found, released())
		}
	})
}

// A HOST IS SILENT FROM ITS LAST WORD ON, not from the start of a read it was heard to
// make for longer than the host grace: a link cut once at that read's end is asked
// again. A stop's, a loss's and a relaunch's passes' reads count alike.
//
// Mutation: count from the ask's start whatever was heard, and each is given up at once.
func TestAHostIsSilentFromItsLastWordOn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const long = DefaultHostGrace + time.Minute
		// afterLong is a host heard for long, then silent.
		afterLong := func(rig *coordRig) *boxAsks {
			asks := &boxAsks{}
			asks.during = func() {
				rig.now = rig.now.Add(long)
				asks.answer(Result{}, HostHeard(errHostSilent, rig.now))
			}
			return asks
		}

		stopped := newCoordRig(t)
		asks := afterLong(stopped)
		stopped.onNode(t, "node-b", asks, &nudges{})
		stopped.launchedBy("t1", "node-a")
		stopped.stop(t)
		stopped.fireRetries()
		if !stopIsKept(t, stopped, stopped.accountant) {
			t.Error("a stop's read was given up with its host silent a moment")
		}
		asks.during = nil
		asks.answer(Result{Text: "halfway", InputTokens: 4000}, nil)
		stopped.fireRetries()
		if got := stopped.accountant.total(); got != 4000 {
			t.Errorf("the stop asked again charged %d tokens, want the 4000 its host read", got)
		}

		lost, _, _ := keepingRig(t)
		lost.onNode(t, "node-b", afterLong(lost), &nudges{})
		launched := lost.launchedBy("t1", "node-a")
		lost.handOver(t, "t1", HandedSecrets{Values: []string{handedToken}})
		lost.coordinator.finish(t.Context(), lost.get("t1"), ending{fence: fenceOf(launched),
			note: &failureNote{reason: "engine_restarted", detail: "the engine that ran the job restarted"}})
		lost.fireRetries() // the ending's own frame asks no other node
		if _, found, _ := lost.pending.Get(t.Context(), "t1"); !found {
			t.Error("a lost run's box was given up with its host silent a moment")
		}

		passes := newCoordRig(t)
		passes.onNode(t, "node-b", afterLong(passes), nil)
		run, asked := passes.launchedBy("t1", "node-a"), passes.now
		passes.now = passes.now.Add(long)
		if passes.coordinator.passesGivenUp(run, asked, HostHeard(errHostSilent, passes.now)) {
			t.Error("a relaunch's passes were given up with their host silent a moment")
		}
	})
}

// WHAT MOVES A HOST'S SILENCE ([silence.after]): its word while it is asked, and never
// its word that its store says nothing, which would keep such a host for ever.
//
// Mutation: let a store's silence move, or drop a word heard before an ask this node
// could not finish, and a case goes red.
func TestOnlyAHostsWordMovesItsSilence(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := func(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }
	for name, tc := range map[string]struct {
		since time.Time // of the same read, zero for none yet
		err   error     // of an ask started at minute 10
		want  time.Time
	}{
		"first, nothing heard":                 {time.Time{}, errHostSilent, at(10)},
		"first, heard":                         {time.Time{}, HostHeard(errHostSilent, at(26)), at(26)},
		"first, its store silent":              {time.Time{}, HostHeard(ErrStoreSilent, at(26)), at(26)},
		"first, not asked":                     {time.Time{}, HostHeard(ErrBoxNotAsked, at(26)), time.Time{}},
		"again, nothing heard":                 {at(5), errHostSilent, at(5)},
		"again, heard":                         {at(5), HostHeard(errHostSilent, at(26)), at(26)},
		"again, its store still silent":        {at(5), HostHeard(ErrStoreSilent, at(26)), at(5)},
		"again, heard, then this node cut off": {at(5), HostHeard(ErrBoxNotAsked, at(26)), at(26)},
		"again, busy":                          {at(5), ErrBoxHostBusy, time.Time{}},
	} {
		s := silence{}
		if !tc.since.IsZero() {
			s = silence{read: "e1", since: tc.since}
		}
		if got := s.after("e1", at(10), tc.err); !got.Equal(tc.want) {
			t.Errorf("%s: silent since %v, want %v", name, got, tc.want)
		}
	}
}

// rowNow is a store whose rows read as now makes them.
type rowNow struct {
	PendingStore
	now func(PendingRun) PendingRun
}

func (s rowNow) Get(ctx context.Context, turnID string) (PendingRun, bool, error) {
	run, found, err := s.PendingStore.Get(ctx, turnID)
	return s.now(run), found, err
}

// A LOST RUN'S SESSION KEPT BY A READ WHOSE ANSWER NEVER CAME IS NOT SAID TO BE LOST: the
// host refuses the read asked again, the session settled. Any other refusal is said.
//
// Mutation: say it of every refusal, or of none, and a case goes red.
func TestASessionAnEarlierReadKeptIsNotSaidLost(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		for _, settled := range []bool{true, false} {
			logs := captureLogs(t)
			rig, _, _ := keepingRig(t)
			rig.onNode(t, "node-b", &boxAsks{err: fmt.Errorf("%w: no loss to read", ErrBoxNotHosted)}, nil)
			run := rig.launchedBy("t1", "node-a")
			run.Ending = &RecordedEnding{ID: "e1", At: rig.now, Reason: "engine_restarted"}
			rig.coordinator.pending = rowNow{rig.pending, func(now PendingRun) PendingRun {
				now.Ending = run.Ending
				if settled {
					now.Capture = &SessionCapture{Launch: now.LaunchID, LaunchSeq: now.LaunchSeq, Final: true,
						State: CaptureLanded}
				}
				return now
			}}
			if err := rig.coordinator.keepLostSession(t.Context(), run, true); err != nil {
				t.Fatalf("keepLostSession = %v", err)
			}
			if said := strings.Contains(logs.String(), "executor_session_not_kept"); said == settled {
				t.Errorf("settled %v: said lost %v in %q", settled, said, logs.String())
			}
		}
	})
}

// A CLAIM HANDED BACK FOR A SILENT HOST IS NOT ASKED AGAIN IN A LOOP. A host that
// is gone announces nothing, so its completion is claimed and asked once in the
// whole grace, and the watch then records the job lost. A host that is back while
// its reads go unanswered announces on its own schedule, and each announcement is
// asked once: an interval after the first, then twice as long each time, up to
// [reannounceCeilingPolls] of them.
//
// Mutations, each red: retry a silent host's collection from the hand-back; drop
// the schedule from the host's announcements.
func TestASilentHostsCompletionIsAskedOnTheSchedule(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		back bool
		want []time.Duration
	}{
		"its host gone": {false, []time.Duration{0}},
		"its host back, its reads unanswered": {true, []time.Duration{0, 15 * time.Second, 45 * time.Second,
			105 * time.Second, 225 * time.Second, 465 * time.Second, 765 * time.Second}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			start := rig.now
			var asked []time.Duration
			asks := &boxAsks{err: fmt.Errorf("%w: node-a", ErrBoxHostSilent)}
			asks.during = func() { asked = append(asked, rig.now.Sub(start)) } //fixedwait:stated the rig's own clock
			rig.onNode(t, "node-b", asks, nil)
			rig.launchedBy("t1", "node-a")
			rig.runner.Finish(Result{Success: true})
			fleet := &roster{now: func() time.Time { return rig.now }}
			fleet.set("node-a", tc.back)
			waiter := func(node string) *Waiter {
				w, err := NewWaiter(WaiterOptions{Fleet: fleetOf(func() time.Time { return rig.now }),
					Queue: rig.queue, Pending: rig.pending, Manager: rig.managers, Node: node,
					Readings: nodeReadings(t, rig.managers), Now: func() time.Time { return rig.now },
					Roster: fleet, SeatHolder: seatsHeldBy("node-b:1"), ClaimDuty: holding, DutyTTL: time.Minute})
				if err != nil {
					t.Fatalf("NewWaiter: %v", err)
				}
				return w
			}
			ticks := []*Waiter{waiter("node-b")}
			if tc.back {
				ticks = append(ticks, waiter("node-a"))
			} else {
				// THE ONE IT ANNOUNCED before it went.
				_, ev := rig.completion("t1")
				if err := rig.queue.Publish(t.Context(), sweControl(), ev); err != nil {
					t.Fatal(err)
				}
			}
			heard := 0
			for ; rig.now.Sub(start) < DefaultHostGrace; rig.now = rig.now.Add(DefaultPollInterval) { //fixedwait:stated the rig's own clock
				for _, w := range ticks {
					tickOnce(t, w)
				}
				rig.queue.mu.Lock()
				sent := slices.Clone(rig.queue.published[heard:])
				heard = len(rig.queue.published)
				rig.queue.mu.Unlock()
				for _, p := range sent {
					if payload, ok := p.event.Data.(*types.ExecutorFinished); ok && p.topic == sweControl() {
						if err := rig.coordinator.OnCompleted(t.Context(), *payload, p.event); err != nil {
							t.Fatalf("OnCompleted at %v: %v", rig.now.Sub(start), err) //fixedwait:stated the rig's own clock
						}
					}
				}
				rig.fireRetries()
			}
			if !slices.Equal(asked, tc.want) {
				t.Errorf("the host was asked at %v within its grace, want %v", asked, tc.want)
			}
			if got := rig.get("t1"); got.Status != StatusRunning || got.Lost != nil {
				t.Fatalf("within the grace the run is %s, lost %v; want it running", got.Status, got.Lost)
			}
			tickOnce(t, ticks[0])
			if lost := rig.get("t1").Lost; (lost != nil) == tc.back {
				t.Errorf("at the end of the grace the run's loss is %+v, its host back %v", lost, tc.back)
			}
		})
	}
}
