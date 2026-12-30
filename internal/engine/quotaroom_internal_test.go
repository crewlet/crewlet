package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// newQuotaRig is [newRoomRig]'s engine whose company makes its boxes in a cluster, in a
// namespace whose quota allows pods of them, on a node that keeps no room of its own.
func newQuotaRig(t *testing.T, pods int64, with ...func(*routerRig, *Dispatcher)) (*roomRig, *kubetest.Cluster) {
	t.Helper()
	manager, cluster := quotaManager(t, pods)
	return newRoomRigOn(t, 0, func(r *routerRig, opts *sandbox.CoordinatorOptions) {
		opts.Manager = manager
		r.e.epoch.current.Store(roomCompany(t, manager, chainMember{key: "api", agent: executor.ClaudeCodeName,
			model: "claude-golden", runIn: config.PlacementKubernetes}))
	}, with...), cluster
}

// quotaManager is a company's one cell, a cluster whose namespace has a quota that allows
// pods of its boxes.
func quotaManager(t *testing.T, pods int64) (*sandbox.Manager, *kubetest.Cluster) {
	t.Helper()
	cluster := kubetest.New(t)
	cluster.SetQuotas(podQuota(pods))
	boxes, err := sandbox.NewKubeBoxes(sandbox.KubeBoxesOptions{
		Namespace: "acme-box", Image: "registry.example/box@sha256:" + strings.Repeat("a", 64), RuntimeClass: "gvisor",
		DefaultSize:   sandbox.KubeSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling:       sandbox.KubeSize{CPUMillicores: 2000, MemoryMiB: 4096},
		MaxRunSeconds: 3600, Owner: "f1eet/node-1", API: cluster.API(),
	})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Kubernetes: boxes},
		Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},

		DefaultPlacement: sandbox.Kubernetes,
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager, cluster
}

// podQuota is a namespace's quota that has room for pods more pods.
func podQuota(pods int64) corev1.ResourceQuota {
	return corev1.ResourceQuota{Status: corev1.ResourceQuotaStatus{
		Hard: corev1.ResourceList{"pods": *resource.NewQuantity(pods, resource.DecimalSI)},
		Used: corev1.ResourceList{"pods": *resource.NewQuantity(0, resource.DecimalSI)},
	}}
}

// A MESSAGE WHOSE RUN'S BOX HAS NO ROOM IN THE COMPANY'S QUOTA WAITS ON ITS AGENT'S INBOX,
// on a node that keeps no room of its own too: its writer is told that is why, it is
// counted waiting for the quota, once however often it asks, and the node's alarms read
// who waits. One turn starts on it once the quota has room.
//
// Mutations, each red: start the turn on a full quota; tell or count it as the node's
// room; read who waits only on a node that keeps room.
func TestAMessageWaitsForRoomInTheCompanysQuota(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, cluster := newQuotaRig(t, 0)
		runLeaves(t, r.routerRig, r.coordinator)
		posted := time.Now()
		ev := r.post(t, "lead", "chat:C2", "what is the build status", 8)
		// ASKED AGAIN WITH THE QUOTA STILL FULL, as mail is whose room another node took.
		if _, err := r.coordinator.HandBack(t.Context(), "swe", sandbox.RoomKey); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if ran := r.ran(); len(ran) != 0 {
			t.Fatalf("turns started on %v, with no room for their boxes", ran)
		}
		if told := toldOf(r.routerRig, ev); told != asideQuotaLine {
			t.Errorf("the writer was told %q, want %q", told, asideQuotaLine)
		}
		if quota, node := r.routed(routeWaited, ruleQuota), r.routed(routeWaited, ruleRoom); quota != 1 || node != 0 {
			t.Errorf("the wake was counted %d times waiting for the quota and %d for the node, want once, for the quota",
				quota, node)
		}
		var read statelog.Reading
		r.e.boxReading(posted.Add(25*time.Minute), &read)
		if read.BoxQuotaHeld != 1 || read.BoxQuotaHeldSeat != "swe" || read.BoxQuotaHeldFor != 25*time.Minute ||
			read.BoxQuotaLacks != "1 in pods" || read.BoxRoomHeld != 0 || !raisedOn(read, statelog.KindBoxQuotaHeld) {
			t.Errorf("swe's message waiting 25m for the quota read %d of %q for %s, short of %q, and %d for the node",
				read.BoxQuotaHeld, read.BoxQuotaHeldSeat, read.BoxQuotaHeldFor, read.BoxQuotaLacks, read.BoxRoomHeld)
		}

		cluster.SetQuotas(podQuota(1))
		time.Sleep(time.Minute)
		synctest.Wait()
		if ran := r.ran(); len(ran) != 1 || !slices.Equal(ran[0], []string{ev.ID.String()}) {
			t.Fatalf("with room in the quota turns started on %v, want one on the message", ran)
		}
		read = statelog.Reading{}
		if r.e.boxReading(time.Now(), &read); read.BoxQuotaHeld != 0 || read.BoxQuotaHeldSeat != "" ||
			read.BoxQuotaLacks != "" {
			t.Errorf("with nobody waiting %d of %q read as waiting", read.BoxQuotaHeld, read.BoxQuotaHeldSeat)
		}
	})
}

// A TURN WHOSE BOX ANOTHER NODE'S TOOK THE LAST ROOM OF KEEPS ITS MESSAGE'S PLACE, since
// when it first asked, and its redelivery stands in line there, told and counted once.
// After a turn that failed for anything else it waits anew, from its redelivery.
//
// Mutations, each red: keep no place for one the quota refused; keep one for any failure.
func TestATurnWhoseBoxTheQuotaRefusedKeepsItsMessagesPlace(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fails error
		kept  bool
		waits uint64
	}{
		"its box refused": {fails: fmt.Errorf("launch: %w", sandbox.ErrNoRoom), kept: true, waits: 1},
		"anything else":   {fails: errors.New("the model would not say"), waits: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var cluster *kubetest.Cluster
				var mu sync.Mutex
				var started [][]string
				tried := func() [][]string {
					mu.Lock()
					defer mu.Unlock()
					return slices.Clone(started)
				}
				r, c := newQuotaRig(t, 0, func(_ *routerRig, d *Dispatcher) {
					d.Turn = func(_ context.Context, req Request) (turn.Result, error) {
						mu.Lock()
						started = append(started, wakeIDsOf(req.Events))
						mu.Unlock()
						if len(tried()) > 1 {
							return turn.Result{Decision: phase.Done}, nil
						}
						cluster.SetQuotas(podQuota(0))
						return turn.Result{}, tc.fails
					}
				})
				cluster = c
				runLeaves(t, r.routerRig, r.coordinator)
				posted := time.Now()
				ev := r.post(t, "lead", "chat:C2", "what is the build status", 8)
				synctest.Wait()
				cluster.SetQuotas(podQuota(1))
				for len(tried()) == 0 {
					time.Sleep(time.Second)
					synctest.Wait()
				}
				if waits := r.coordinator.PodWaits(); waits.Agents != 1 || waits.Since.Equal(posted) != tc.kept {
					t.Errorf("once the turn failed %+v wait, want the agent, since %s: %t", waits, posted, tc.kept)
				}
				cluster.SetQuotas(podQuota(1))
				time.Sleep(10 * time.Minute)
				synctest.Wait()
				want := []string{ev.ID.String()}
				if ran := tried(); len(ran) != 2 || !slices.Equal(ran[1], want) {
					t.Errorf("with room again turns started on %v, want a second on %v", ran, want)
				}
				if counted := r.routed(routeWaited, ruleQuota); counted != tc.waits {
					t.Errorf("the message was counted waiting %d times, want %d", counted, tc.waits)
				}
			})
		})
	}
}

// A COLLEAGUE CALLED INTO A MEET WHILE THE QUOTA CANNOT BE READ IS SAID TO BE UNAVAILABLE,
// as it is asked and as its place is claimed: nobody could tell whether it has room, which
// a full quota says.
//
// Mutation: answer its caller that there is no room for any reason, and it goes red.
func TestAColleagueWhoseQuotaCannotBeReadIsUnavailable(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	manager, cluster := quotaManager(t, 0)
	r.rt.coordinator.SetManager(manager)
	withLaunchModels(t, r.e, harnessProvider(t, chainMember{key: "default", agent: executor.ClaudeCodeName,
		model: "claude-golden"}))
	if needs := r.e.turnNeeds(t.Context(), "swe"); !needs.Pod {
		t.Fatalf("the premise: swe's run needs %+v, want a pod", needs)
	}
	caller, err := r.e.callerRun(t.Context(), "lead-turn")
	if err != nil {
		t.Fatal(err)
	}
	holder := r.e.meetHolder(uuid.New(), caller, nil)
	for refused, want := range map[int]meet.Reason{
		0: meet.ReasonNoRoom, http.StatusInternalServerError: meet.ReasonUnavailable,
	} {
		cluster.RefuseQuotas(refused)
		none := declined("swe", want)
		if _, answer, settled := holder.standing(t.Context(), "swe", ""); !settled || answer != none {
			t.Errorf("with the quota's list answered %d swe stands as %+v, settled %v; want %+v", refused, answer,
				settled, none)
		}
		if answer := holder.claim(t.Context(), "swe", topicOfCall(caller, holder.conversation)); answer != none {
			t.Errorf("with the quota's list answered %d swe's claim is answered %+v, want %+v", refused, answer, none)
		}
	}
	cluster.RefuseQuotas(0)
	cluster.SetQuotas(podQuota(1))
	if _, answer, settled := holder.standing(t.Context(), "swe", ""); settled {
		t.Errorf("with room in the quota swe stands as %+v, want it left to be asked", answer)
	}
}

// A QUOTA THAT COULD NOT BE READ KEEPS NO MAIL FROM ITS AGENT: its turn starts, and its
// launch asks the cluster. The agent of a meet's later message leaves then as one nobody
// could tell of, and for no room only on a full one.
//
// Mutations, each red: set the mail aside on any error; have the agent leave for no room
// whatever kept its run from it.
func TestAQuotaThatCannotBeReadHoldsNoTurnBack(t *testing.T) {
	t.Parallel()
	r, cluster := newQuotaRig(t, 0)
	leaves := func(want meet.Reason, quota string) {
		t.Helper()
		var why meet.Reason
		room, err := r.e.meetRunRoom(t.Context(), "swe", "")
		if room.Release(); err != nil {
			why = claimRefusal(err)
		}
		if why != want {
			t.Errorf("%s swe leaves its meet for %q, want %q", quota, why, want)
		}
	}
	leaves(meet.ReasonNoRoom, "on a full quota")
	cluster.RefuseQuotas(http.StatusInternalServerError)
	leaves(meet.ReasonUnavailable, "on a quota not read")
	ev := r.post(t, "lead", "chat:C2", "what is the build status", 8)
	if ran := r.ran(); len(ran) != 1 || !slices.Equal(ran[0], []string{ev.ID.String()}) {
		t.Fatalf("turns started on %v, want one on the message", ran)
	}
	cluster.RefuseQuotas(0)
	cluster.SetQuotas(podQuota(1))
	leaves("", "with room in the quota")
}
