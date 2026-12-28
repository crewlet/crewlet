package engine

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// podsRig is a node's pods for questions in a stand-in for its cluster, which has each up
// after takes.
type podsRig struct {
	*questionPods
	stop  context.CancelFunc
	waits sync.WaitGroup

	guard sync.Mutex
	takes time.Duration
	// broken is why none can be made, and full that the company may have no more.
	broken, full error
	looks        int // How often the cluster was asked for room.
	pods         []*standInPod
}

// standInPod is a pod as its keeper has one: "making", "up", "failed", "given up" or "closed".
type standInPod struct {
	r    *podsRig
	of   *podSpec
	is   string
	gone chan struct{}
	end  func()
}

func (p *standInPod) Gone() <-chan struct{} { return p.gone }

func (p *standInPod) Run(context.Context, boxrun.Job) (*boxrun.Outcome, error) {
	return nil, errors.New("a stand-in runs nothing")
}

func (p *standInPod) Close() {
	p.r.guard.Lock()
	defer p.r.guard.Unlock()
	p.is = "closed"
	p.end()
}

// newPodsRig is one whose company has its questions' boxes made in the cluster.
//
//fixedwait:bubble
func newPodsRig(t *testing.T, takes time.Duration) *podsRig {
	t.Helper()
	r := &podsRig{takes: takes}
	life, stop := context.WithCancel(t.Context())
	r.stop = stop
	r.questionPods = &questionPods{life: func() context.Context { return life }, keeping: &r.waits,
		room: func(context.Context, *podSpec) error {
			r.guard.Lock()
			defer r.guard.Unlock()
			if r.looks++; r.looks == 10_000 {
				t.Error("the cluster is asked for room without a pause")
				stop() // The bubble's clock stands still for as long as it is.
			}
			return r.full
		},
		open: func(ctx context.Context, of *podSpec) (podBox, error) {
			p := &standInPod{r: r, of: of, is: "making", gone: make(chan struct{})}
			p.end = sync.OnceFunc(func() { close(p.gone) })
			r.guard.Lock()
			r.pods = append(r.pods, p)
			up := time.After(r.takes)
			r.guard.Unlock()
			err := error(nil)
			select {
			case <-up:
			case <-ctx.Done():
				err = ctx.Err()
			}
			r.guard.Lock()
			defer r.guard.Unlock()
			switch {
			case err != nil:
				p.is = "given up"
				return nil, err
			case r.broken != nil:
				p.is = "failed"
				return nil, r.broken
			}
			p.is = "up"
			return p, nil
		}}
	r.follow(aPodSpec())
	return r
}

// aPodSpec is one revision's.
func aPodSpec() *podSpec {
	return &podSpec{cell: &sandbox.KubeBoxes{}, lasts: 6 * time.Hour,
		needs: harness.BoxNeeds{Dirs: []string{"/state", "/work"}, Apart: []string{"192.0.2.7:443"}}}
}

// now has the cluster be as set says from here on.
func (r *podsRig) now(set func(r *podsRig)) {
	r.guard.Lock()
	defer r.guard.Unlock()
	set(r)
}

// shows is what has become of each pod so far, in the order that they were begun.
func (r *podsRig) shows() string {
	synctest.Wait()
	r.guard.Lock()
	defer r.guard.Unlock()
	var is []string
	for _, p := range r.pods {
		is = append(is, p.is)
	}
	return strings.Join(is, ", ")
}

// askForPod is the pod of a question asked under of, or why it has none, after how long.
//
//fixedwait:bubble
func (r *podsRig) askForPod(t *testing.T, of *podSpec) (pod *standInPod, waited time.Duration, err error) {
	t.Helper()
	begun := time.Now()
	box, err := r.take(t.Context(), of.cell, of.needs)
	pod, _ = box.(*standInPod)
	return pod, time.Since(begun), err
}

// ONE POD STANDS READY FOR THE NEXT QUESTION ONCE SOMEBODY HAS ASKED, so only the first waits
// for its own. It goes when nobody has asked for ten minutes, and no pod that a question has
// is ended by anybody but its run.
//
// Mutations, each red: make none ahead; make one before anybody asked; keep it for good;
// close what was given.
func TestOnePodStandsReadyForTheNextQuestion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPodsRig(t, 2*time.Second)
		if is := r.shows(); is != "" {
			t.Errorf("before anybody asked there is a pod: %s", is)
		}
		var given []*standInPod
		for i, wait := range []time.Duration{2 * time.Second, 0, 0} {
			pod, waited, err := r.askForPod(t, r.spec)
			if err != nil || waited != wait || slices.Contains(given, pod) {
				t.Errorf("question %d waited %s for its pod, want %s (%v)", i, waited, wait, err)
			}
			given = append(given, pod)
			time.Sleep(time.Minute)
		}
		time.Sleep(questionPodIdle - 2*time.Minute)
		if is := r.shows(); is != "up, up, up, up" {
			t.Errorf("nine minutes after the last of three questions its pods are: %s", is)
		}
		time.Sleep(2 * time.Minute)
		if is := r.shows(); is != "up, up, up, closed" {
			t.Errorf("eleven minutes after it they are: %s", is)
		}
	})
}

// A QUESTION THAT WAS SAID TO BE ON ITS WAY FINDS ITS POD READY, however often that was said.
// One that never comes holds the room for ten minutes from the last word of it.
//
// Mutations, each red: make a pod as a question comes alone; make one with each word; keep it
// for a question that never came.
func TestAQuestionOnItsWayFindsItsPodReady(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPodsRig(t, 2*time.Second)
		r.expect()
		time.Sleep(5 * time.Minute)
		r.expect()
		time.Sleep(questionPodIdle - time.Minute)
		if is := r.shows(); is != "up" {
			t.Errorf("nine minutes after the last word of a question there are: %s", is)
		}
		if _, waited, err := r.askForPod(t, r.spec); err != nil || waited != 0 {
			t.Errorf("it waited %s for its pod (%v)", waited, err)
		}

		never := newPodsRig(t, 2*time.Second)
		never.expect()
		time.Sleep(questionPodIdle + time.Minute)
		if is := never.shows(); is != "closed" {
			t.Errorf("eleven minutes after the word of one that never came there are: %s", is)
		}
	})
}

// A QUESTION WAITS FIVE SECONDS FOR ITS POD AT MOST, from when that was begun, and the pod
// goes on for a later one: no second is made beside it, and no question waits for it anew.
//
// Mutations, each red: count from the question; end the pod with the wait; make one a question.
func TestAQuestionWaitsOnlySoLongForItsPod(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPodsRig(t, 20*time.Second)
		// Whoever asked went away, and the next has what is left of the wait.
		gone, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := r.take(gone, r.spec.cell, r.spec.needs); !errors.Is(err, errPodInMaking) {
			t.Errorf("a question that was given up ended with %v", err)
		}
		for _, wait := range []time.Duration{4 * time.Second, 0} {
			if _, waited, err := r.askForPod(t, r.spec); !errors.Is(err, errPodInMaking) || waited != wait {
				t.Errorf("a question waited %s for a pod that takes 20 seconds, want %s (%v)", waited, wait, err)
			}
			time.Sleep(time.Second)
		}
		if is := r.shows(); is != "making" {
			t.Errorf("three questions have: %s", is)
		}
		time.Sleep(14 * time.Second)
		if _, waited, err := r.askForPod(t, r.spec); err != nil || waited != 0 {
			t.Errorf("once it was up a question waited %s for it (%v)", waited, err)
		}
		time.Sleep(3 * time.Second)
		if _, waited, err := r.askForPod(t, r.spec); !errors.Is(err, errPodInMaking) || waited != 2*time.Second {
			t.Errorf("a question waited %s for one begun three seconds before it, want 2s (%v)", waited, err)
		}
	})
}

// TWO QUESTIONS AT ONCE NEVER SHARE A POD, and only one is kept of those that came too late.
//
// Mutation: hand a pod on that a question has; keep both.
func TestTwoQuestionsNeverShareAPod(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPodsRig(t, 2*time.Second)
		both := func() (pods []*standInPod) {
			var asking sync.WaitGroup
			for range 2 {
				asking.Go(func() {
					pod, _, _ := r.askForPod(t, r.spec)
					r.guard.Lock()
					defer r.guard.Unlock()
					pods = append(pods, pod)
				})
			}
			asking.Wait()
			return pods
		}
		if pods := both(); pods[0] == nil || pods[1] == nil || pods[0] == pods[1] {
			t.Errorf("two questions at once had %v", pods)
		}
		if is := r.shows(); is != "up, up, making" {
			t.Errorf("after them there are: %s", is)
		}
		time.Sleep(time.Minute)
		r.now(func(r *podsRig) { r.takes = time.Minute })
		if _, _, err := r.askForPod(t, r.spec); err != nil {
			t.Fatal(err)
		}
		if pods := both(); pods[0] != nil || pods[1] != nil {
			t.Errorf("two questions had %v of pods that take a minute", pods)
		}
		if is := r.shows(); is != "up, up, up, making, given up" && is != "up, up, up, given up, making" {
			t.Errorf("after them there are: %s", is)
		}
	})
}

// A STANDING POD GIVES ITS ROOM TO AN AGENT'S RUN: it is gone within half a minute of the
// company having no box beside it, and none is made ahead while that is so. A question tries
// for one of its own all the same.
//
// Mutations, each red: weigh nothing while it stands; make the next one at once; weigh
// nothing before one is made ahead; hold a question to the pause.
func TestAStandingPodGivesItsRoomToAnAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPodsRig(t, time.Second)
		ask := func() {
			t.Helper()
			if _, waited, err := r.askForPod(t, r.spec); err != nil || waited != time.Second {
				t.Errorf("a question waited %s for its own pod (%v)", waited, err)
			}
		}
		ask()
		time.Sleep(time.Minute)
		r.now(func(r *podsRig) { r.full = fmt.Errorf("its quota: %w", sandbox.ErrNoRoom) })
		time.Sleep(questionPodLooks)
		if is := r.shows(); is != "up, closed" {
			t.Errorf("with no room for an agent's box there are: %s", is)
		}
		ask()
		if is := r.shows(); is != "up, closed, up" {
			t.Errorf("a question then leaves: %s", is)
		}
		time.Sleep(questionBoxRest)
		ask()
		if is := r.shows(); is != "up, closed, up, up" {
			t.Errorf("a minute later, with no room yet, one leaves: %s", is)
		}
		r.now(func(r *podsRig) { r.full = errors.New("the cluster did not answer") })
		time.Sleep(questionBoxRest)
		ask()
		time.Sleep(time.Minute)
		if is := r.shows(); is != "up, closed, up, up, up, up" {
			t.Errorf("with nothing said against it, one leaves: %s", is)
		}
	})
}

// WHAT KEEPS A POD FROM BEING MADE IS SAID ONCE, and for a minute no question waits to learn it
// again. That the company's boxes are all in use says nothing of the next question's.
//
// Mutations, each red: try with every question; say it with each; rest for want of room too.
//
// NOT PARALLEL: it reads the process's log.
func TestWhatKeepsAPodFromBeingMadeIsSaidOnce(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		r := newPodsRig(t, 0)
		said := func() (lines int) {
			for _, line := range logs.records(t) {
				if line["msg"] == "assistant_box_not_made" {
					lines++
				}
			}
			return lines
		}
		r.now(func(r *podsRig) { r.broken = errors.New("its cluster said sk-ant-api03-" + strings.Repeat("x", 40)) })
		for range 3 {
			_, _, err := r.askForPod(t, r.spec)
			if why := "the last one could not be made: its cluster said "; err == nil || !strings.HasPrefix(err.Error(), why) ||
				strings.Contains(err.Error(), "xxxx") {
				t.Errorf("a question was told %v", err)
			}
			time.Sleep(time.Second)
		}
		if is := r.shows(); is != "failed" || said() != 1 {
			t.Errorf("three questions tried: %s, and it was said %d times", is, said())
		}
		time.Sleep(questionBoxRest)
		r.now(func(r *podsRig) { r.broken = fmt.Errorf("its quota: %w", sandbox.ErrNoRoom) })
		for range 2 {
			if _, _, err := r.askForPod(t, r.spec); !errors.Is(err, errNoPodRoom) {
				t.Errorf("with every box in use a question was told %v", err)
			}
		}
		r.now(func(r *podsRig) { r.broken = nil })
		if _, _, err := r.askForPod(t, r.spec); err != nil || said() != 1 {
			t.Errorf("with room again it was told %v; it was said %d times", err, said())
		}
		if is := r.shows(); is != "failed, failed, failed, up, up" {
			t.Errorf("there are: %s", is)
		}
	})
}

// A REVISION'S PODS ARE ITS OWN. The one that stands goes with the revision that it was made
// under, and the next one's is made at once where somebody has just asked. A question that
// began under the older is answered from a pod of its own, never from the newer's.
//
// Mutations, each red: leave the older one standing; give a question whichever stands; keep
// one for a revision that has none.
func TestARevisionsPodsAreItsOwn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPodsRig(t, time.Second)
		older := r.spec
		if _, _, err := r.askForPod(t, older); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		newer := aPodSpec()
		r.follow(newer)
		time.Sleep(time.Minute)
		if is := r.shows(); is != "up, closed, up" || r.pods[2].of != newer {
			t.Fatalf("under a newer revision there are: %s", is)
		}
		stands := r.pods[2]
		pod, _, err := r.askForPod(t, older)
		if err != nil || pod.of.cell != older.cell {
			t.Errorf("a question of the older one had %+v (%v)", pod, err)
		}
		if pod, waited, err := r.askForPod(t, newer); err != nil || pod != stands || waited != 0 {
			t.Errorf("one of the newer had %+v after %s (%v)", pod, waited, err)
		}
		time.Sleep(time.Second)
		// A run that needs what the standing one has not has one of its own too.
		more := &podSpec{cell: newer.cell, needs: harness.BoxNeeds{Dirs: []string{"/work", "/other"}}}
		if pod, _, err := r.askForPod(t, more); err != nil || !slices.Contains(pod.of.needs.Dirs, "/other") {
			t.Errorf("a run that writes more had %+v (%v)", pod, err)
		}
		r.follow(nil)
		time.Sleep(time.Minute)
		if is := r.shows(); is != "up, closed, up, up, closed, up" || r.next != nil {
			t.Errorf("under a revision without boxes in the cluster there are: %s", is)
		}
	})
}

// NO POD OUTLIVES ITS NODE'S TEARDOWN but one that a run has: the one that stands goes, one
// that is being made is given up, and a question that comes then has none and waits for none.
//
// Mutation: keep it on a context of its own, and the teardown waits ten minutes for it.
func TestNoStandingPodOutlivesItsNode(t *testing.T) {
	t.Parallel()
	for state, takes := range map[string]time.Duration{"closed": time.Second, "given up": time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			r := newPodsRig(t, time.Second)
			if _, _, err := r.askForPod(t, r.spec); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			r.now(func(r *podsRig) { r.takes = takes })
			if _, _, err := r.askForPod(t, r.spec); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Second)
			down := time.Now()
			r.stop()
			r.waits.Wait()
			if is := r.shows(); is != "up, up, "+state || !time.Now().Equal(down) {
				t.Errorf("%s after its node began to go down there are: %s", time.Since(down), is)
			}
			if _, waited, err := r.askForPod(t, r.spec); err == nil || waited != 0 || r.shows() != "up, up, "+state {
				t.Errorf("a question then waited %s, and was told %v", waited, err)
			}
			r.follow(aPodSpec())
			if is := r.shows(); is != "up, up, "+state {
				t.Errorf("a revision then leaves: %s", is)
			}
		})
	}
}

// ONE THAT THE CLUSTER ENDS IS NOT MADE AGAIN AT ONCE, which could go on without end: a
// question's own shows first that they can be made. One that ends with its run says nothing of
// the next.
//
// Mutations, each red: make the next one as one goes; pause for a run's end too.
func TestAPodThatTheClusterEndsIsNotMadeAgainAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPodsRig(t, time.Second)
		for range 2 {
			pod, _, err := r.askForPod(t, r.spec)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Second) // The next one stands before the run ends.
			pod.Close()
			time.Sleep(2 * time.Second)
		}
		if is := r.shows(); is != "closed, closed, up" {
			t.Fatalf("after two runs there are: %s", is)
		}
		r.pods[2].end()
		if is := r.shows(); is != "closed, closed, closed" {
			t.Errorf("once the cluster ended the next one there are: %s", is)
		}
		if _, waited, err := r.askForPod(t, r.spec); err != nil || waited != time.Second {
			t.Errorf("a question then waited %s for its own (%v)", waited, err)
		}
		if is := r.shows(); is != "closed, closed, closed, up, making" {
			t.Errorf("after it there are: %s", is)
		}
	})
}

// A RUN HAS HALF OF WHAT ITS POD MAY LAST AT LEAST, however long that stood: an older one is
// made anew while questions may come.
//
// Mutation: let one stand to its deadline, and a run ends with it.
func TestAStandingPodLeavesARunHalfItsTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPodsRig(t, time.Second)
		short := aPodSpec()
		short.lasts = 10 * time.Minute
		r.follow(short)
		if _, _, err := r.askForPod(t, short); err != nil {
			t.Fatal(err)
		}
		time.Sleep(4 * time.Minute)
		if is := r.shows(); is != "up, up" {
			t.Errorf("four minutes on there are: %s", is)
		}
		time.Sleep(2 * time.Minute)
		if is := r.shows(); is != "up, closed, up" {
			t.Errorf("six minutes on there are: %s", is)
		}
	})
}

// podCompany is a company whose Ask Crewlet answers on main or other, from boxes in its
// cluster, each entry's calls going to an address of its own.
const podCompany = `name: Acme
assistant: {model: "fleet:both"}
providers:
  sandbox:
    kubernetes:
      namespace: acme-box
      image: "registry.example/box@sha256:0123456701234567012345670123456701234567012345670123456701234567"
      runtime_class: gvisor
      default_size: {cpu_millicores: 500, memory_mib: 1024}
      ceiling: {cpu_millicores: 2000, memory_mib: 4096}
      max_run_seconds: 3600
    default_run_in: kubernetes
  llm:
    main:
      harness: claude-code
      model: sonnet
      state_dir: STATE/main
      env: {ANTHROPIC_BASE_URL: "https://192.0.2.7:8443"}
      auth: {mode: api-key, api_key: "sk-ant-fake-question-key"}
    other:
      harness: claude-code
      model: sonnet
      state_dir: STATE/other
      env: {ANTHROPIC_BASE_URL: "https://192.0.2.8"}
      auth: {mode: api-key, api_key: "sk-ant-fake-question-key"}
  llm_fleets:
    both: {name: Both, members: [main, other]}
`

// noNames is a server that no name service answers.
func noNames(_ context.Context, _, host string) ([]netip.Addr, error) {
	at, err := netip.ParseAddr(host)
	if err != nil {
		return nil, err
	}
	return []netip.Addr{at}, nil
}

// podQuestions is a rig whose company is podCompany, in a cluster that refuses every pod, and
// how many it refused.
func podQuestions(t *testing.T) (r *questionRig, refused func() int) {
	t.Helper()
	manager, cluster := quotaManager(t, 0)
	cluster.SetQuota(0)
	c, err := NewCompany(parseCompany(t, strings.ReplaceAll(podCompany, "STATE", t.TempDir())))
	if err != nil {
		t.Fatal(err)
	}
	c.catalogue = manager
	r = newQuestionRig(t, &sandbox.Local{})
	r.c = c
	r.e.questionPods = newQuestionPods(r.e)
	r.e.questionPods.open = func(ctx context.Context, of *podSpec) (podBox, error) { return r.e.openQuestionPod(ctx, of, noNames) }
	r.e.teardownSignal()
	t.Cleanup(func() {
		r.e.beginTeardown(errors.New("the case is over"))
		r.e.preparing.Wait()
	})
	return r, cluster.Refused
}

// A POD IS MADE FOR WHICHEVER MODEL ANSWERS NEXT, on the servers that take questions and make
// agents' boxes, and on no other.
//
// Mutations, each red: make it for the first model alone; make one on a server that takes no
// questions.
func TestAPodIsMadeForWhicheverModelAnswersNext(t *testing.T) {
	t.Parallel()
	r, _ := podQuestions(t)
	spec := r.e.questionPodSpec(r.c)
	if spec == nil || spec.lasts != time.Hour {
		t.Fatalf("a pod is made with %+v", spec)
	}
	for _, key := range []string{"main", "other"} {
		needs, err := r.c.Helpers[key].(*harness.Provider).BoxNeeds(assistant.BoxDir)
		if err != nil || !spec.has(spec.cell, needs) {
			t.Errorf("a run on %s needs %+v, and a pod is made with %+v (%v)", key, needs, spec.needs, err)
		}
	}
	for _, at := range []string{"192.0.2.7:8443", "192.0.2.8:443"} {
		if n := len(spec.needs.Apart) - len(slices.DeleteFunc(slices.Clone(spec.needs.Apart), func(one string) bool { return one == at })); n != 1 {
			t.Errorf("%s is tried %d times from a pod: %q", at, n, spec.needs.Apart)
		}
	}
	if len(spec.needs.Dirs) != 3 {
		t.Errorf("a pod is made with the directories %q", spec.needs.Dirs)
	}
	for _, roles := range [][]string{{"data", "seats"}, {"data", "ingress"}} {
		boot := &config.Bootstrap{}
		boot.Node.Roles = roles
		if got := (&Engine{profile: boot.Profile("")}).questionPodSpec(r.c); got != nil {
			t.Errorf("a server that has only the roles %q makes a pod with %+v", roles, got)
		}
	}
	for name, doc := range map[string]string{
		"Ask Crewlet is off":       strings.Replace(podCompany, "assistant: {model: \"fleet:both\"}\n", "", 1),
		"its boxes are containers": questionCompany,
	} {
		of := &Company{Config: parseCompany(t, strings.ReplaceAll(doc, "STATE", "/state")), catalogue: r.c.catalogue, Helpers: r.c.Helpers}
		if got := r.e.questionPodSpec(of); got != nil {
			t.Errorf("where %s a pod is made with %+v", name, got)
		}
	}
}

// A QUESTION OF AN ENTRY THAT HAS ITS RUNS IN THE CLUSTER ASKS FOR A POD THERE, and why it
// gets none comes back through the harness and the box's own end: that the company's boxes are
// all in use is still told from a cluster that failed.
//
// Mutations, each red: put the reason in words on the way; ask on a server that makes no
// agents' boxes.
func TestAQuestionsPodIsAskedOfTheCluster(t *testing.T) {
	t.Parallel()
	r, refused := podQuestions(t)
	r.boxed = func(_ llm.Provider, box harness.Box) (llm.Provider, error) {
		return entryInBox(r.c.Helpers["main"], box)
	}
	r.box.Files = harness.BoxFiles{Dir: assistant.BoxDir, Bytes: 1 << 20, Laid: func() []byte { return nil },
		Left: func([]byte, string) { t.Error("a box that never was left files") }}
	if by, told := r.asked(t); by != "here" || told != "without one: "+errNoPodRoom.Error() || refused() != 1 {
		t.Errorf("it was answered %s, told %q; the cluster refused %d pods", by, told, refused())
	}
	if err := r.e.questionPods.room(t.Context(), r.e.questionPodSpec(r.c)); !errors.Is(err, sandbox.ErrNoRoom) {
		t.Errorf("the room for one more is %v", err)
	}
	boot := &config.Bootstrap{}
	boot.Node.Roles = []string{"data", "ingress"}
	r.e.profile = boot.Profile("")
	if by, told := r.asked(t); by != "here" || !strings.HasPrefix(told, "without one: this server makes no boxes") || refused() != 1 {
		t.Errorf("on a server that makes none it was answered %s, told %q; the cluster refused %d pods", by, told, refused())
	}
}

// THE WORD OF A QUESTION ON ITS WAY REACHES THE CLUSTER through Ask Crewlet's models, which
// is where the API brings it.
//
// Mutation: hear it and make nothing.
func TestAQuestionOnItsWayIsToldToTheCluster(t *testing.T) {
	t.Parallel()
	manager, cluster := quotaManager(t, 0)
	cluster.SetQuota(0)
	cell, ok := manager.ClosedPods()
	if !ok {
		t.Fatal("the cluster makes no closed pods")
	}
	e := &Engine{}
	e.questionPods = newQuestionPods(e)
	e.questionPods.follow(&podSpec{cell: cell, lasts: time.Hour})
	if n := cluster.DryRunsRefused(); n != 0 {
		t.Errorf("before any word the cluster was asked %d times", n)
	}
	AssistantModels(e).Expect()
	e.preparing.Wait()
	if n := cluster.DryRunsRefused(); n != 1 {
		t.Errorf("with a question on its way the cluster was asked for a pod's room %d times", n)
	}
}

// A POD IS TRIED AT THE ADDRESSES THAT THIS SERVER KNOWS OF WHAT IT MUST NOT REACH, never at
// its own loopback, where only it answers. With none to try there is no pod at all: nothing
// would show that it is closed.
//
// Mutations, each red: try the loopback; make the pod all the same.
func TestAPodIsTriedAtWhatItMustNotReach(t *testing.T) {
	t.Parallel()
	names := append(hostPorts("http://192.0.2.7:8080/mcp", "https://192.0.2.8", "http://[2001:db8::1]/", "", "::"),
		"[::ffff:192.0.2.9]:443", "127.0.0.1:443", "[::1]:443", "0.0.0.0:443", "nobody.example:443", "192.0.2.10",
		"192.0.2.10:https", "192.0.2.10:70000")
	got, err := addressesOf(t.Context(), names, noNames)
	want := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.7:8080"), netip.MustParseAddrPort("192.0.2.8:443"),
		netip.MustParseAddrPort("[2001:db8::1]:80"), netip.MustParseAddrPort("192.0.2.9:443")}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%q are tried at %v, want %v (%v)", names, got, want, err)
	}
	r, refused := podQuestions(t)
	spec := r.e.questionPodSpec(r.c)
	if _, err := r.e.openQuestionPod(t.Context(), spec, noNames); !errors.Is(err, sandbox.ErrNoRoom) || refused() != 1 {
		t.Errorf("a pod with addresses to try ended with %v", err)
	}
	for _, apart := range [][]string{nil, {"127.0.0.1:443"}} {
		spec.needs.Apart = apart
		if _, err := r.e.openQuestionPod(t.Context(), spec, noNames); err == nil || !strings.Contains(err.Error(), "no address") || refused() != 1 {
			t.Errorf("one with %q ended with %v, and the cluster was asked for %d", apart, err, refused())
		}
	}
}
