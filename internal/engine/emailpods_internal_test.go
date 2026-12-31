package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
)

// podDoc is the settings of [emailDoc] with agents' commands in pods, as a company has them that a cluster runs.
var podDoc = strings.NewReplacer(
	"    default_run_in: container\n    local: {image: ghcr.io/example/box:1}\n",
	"    default_run_in: kubernetes\n    kubernetes: {image: \"ghcr.io/example/box@sha256:"+strings.Repeat("a", 64)+"\", namespace: boxes, "+
		"runtime_class: gvisor, max_run_seconds: 3600, default_size: {cpu_millicores: 500, memory_mib: 1024}, "+
		"ceiling: {cpu_millicores: 1000, memory_mib: 2048}}\n",
	"{model: sonnet}", "{model: sonnet, auth: {mode: api-key, api_key: \"${ANTHROPIC_API_KEY}\"}}",
).Replace(emailDoc)

// aCluster is the machines of a cluster in a [mailWorld]. A pod comes as far with port 25 as the world's
// boxes do, unless the machine that it is on says otherwise.
type aCluster struct {
	// out is how far a pod comes with port 25, by its machine, and six is that over IPv6.
	out, six map[string]sandbox.Reach
	// late is how long after a pod its rule is in force, wakes how long after it its network is up, and
	// wakesSix its IPv6.
	late, wakes, wakesSix time.Duration
	// noWeb is that no pod gets to the web, blind why nothing can be tried from a pod, and loses whether
	// the try at one address is lost, by which of all the tries it is in.
	noWeb bool
	blind error
	loses func(try int, at netip.AddrPort) bool
	// full is a machine that takes no pod, and ready what one of the test's own needs to start. These go to
	// worker-1 unless they ask for another, which wanted has, "" for any.
	full   string
	ready  time.Duration
	wanted []string
	// open are the pods that agents are in.
	open []sandbox.Inside
	// made is how many pods there were, tries how often anything was tried from one, and visits how often
	// each address was reached at port 25.
	made, tries int
	visits      map[netip.Addr]int
}

// openSix is a machine whose rule holds nothing of IPv6.
var openSix = map[string]sandbox.Reach{"worker-1": sandbox.Reached}

// on is a pod on the machine called name that starts now, as its cell hands it on. A connection has two
// packets, a second apart, and each address is tried a moment after the one before it.
func (o *mailWorld) on(name string) sandbox.Inside {
	starts, pod := time.Now(), sandbox.Inside{On: name}
	o.is(func(o *mailWorld) {
		o.cluster.made++
		pod.ID = fmt.Sprintf("pod-%d", o.cluster.made)
	})
	pod.Try = func(ctx context.Context, to []netip.AddrPort, within time.Duration) ([]sandbox.Reach, error) {
		var c aCluster
		var boxes sandbox.Reach
		o.is(func(o *mailWorld) { o.cluster.tries++; c, boxes = o.cluster, o.boxes })
		if c.blind != nil {
			return nil, c.blind
		}
		age := time.Since(starts) //fixedwait:measure how old the simulated pod is on the case's bubble clock: what it reaches rests on it, and no claim
		// comes is how far a packet comes that leaves so much later.
		comes := func(at netip.AddrPort, sent time.Duration) sandbox.Reach {
			old := age + sent
			switch {
			case old < c.wakes, at.Addr().Is6() && old < c.wakesSix, at.Port() == 443 && c.noWeb && old >= c.late:
				return sandbox.Unanswered
			case at.Port() == 443, old < c.late:
				return sandbox.Reached
			case at.Addr().Is6():
				return cmp.Or(c.six[name], sandbox.Unanswered)
			}
			return cmp.Or(c.out[name], boxes)
		}
		got, ends, lost := make([]sandbox.Reach, len(to)), time.Duration(0), error(nil)
		for i, at := range to {
			if c.loses != nil && c.loses(c.tries, at) {
				lost = errors.New("the exec was lost")
				continue
			}
			sent := time.Duration(i) * time.Millisecond
			for got[i] = comes(at, sent); got[i] == sandbox.Unanswered && sent+time.Second < within; {
				sent += time.Second
				got[i] = comes(at, sent)
			}
			switch {
			case got[i] == sandbox.Unanswered:
				sent = within
			case got[i] == sandbox.Reached && at.Port() == 25:
				o.is(func(o *mailWorld) { o.cluster.visits[at.Addr()]++ })
			}
			ends = max(ends, sent)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(ends): //fixedwait:simulated the time that connections take from a pod, on the case's bubble clock
			return got, lost
		}
	}
	return pod
}

// pod is [emailWorld.pod] in this cluster, and pods [emailWorld.pods].
func (o *mailWorld) pod(ctx context.Context, _ *Company, on string, look sandbox.Admit) error {
	var takes time.Duration
	var broken error
	o.is(func(o *mailWorld) {
		o.cluster.wanted = append(o.cluster.wanted, on)
		if takes, broken = o.cluster.ready, o.broken; broken == nil && on != "" && on == o.cluster.full {
			takes, broken = sandbox.KubeStartBudget, sandbox.ErrUnplaced
		}
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(takes): //fixedwait:simulated the time a pod takes to start, or to find no place, on the case's bubble clock
	}
	if broken != nil {
		return broken
	}
	return look(ctx, o.on(cmp.Or(on, "worker-1")))
}

func (o *mailWorld) pods(context.Context, *Company) (open []sandbox.Inside, err error) {
	o.is(func(o *mailWorld) { open, err = slices.Clone(o.cluster.open), o.broken })
	return open, err
}

// connects is whether this server itself gets a connection there, which at port 25 is a visit too.
func (o *mailWorld) connects(_ context.Context, to netip.AddrPort) (there bool) {
	o.is(func(o *mailWorld) {
		there = to.Addr().Is4() || !o.noSix && (to.Port() != 25 || !o.noSixMail)
		if there && to.Port() == 25 {
			o.cluster.visits[to.Addr()]++
		}
	})
	return there
}

// aClusterServer is [aMailServer] whose agents work in pods, each of which a rule keeps from port 25.
//
//fixedwait:bubble
func aClusterServer(t *testing.T) (*Engine, *mailWorld) {
	t.Helper()
	e, o := aMailServerOf(t, coordmem.NewFleet(), "node-a", podDoc)
	o.is(func(o *mailWorld) {
		o.boxes, o.cluster.visits = sandbox.Unanswered, map[netip.Addr]int{}
		o.has["A gmail.com"], o.has["AAAA gmail.com"] = []string{elsewhere.String()}, []string{"2606:2800:21f::443"}
		o.has["AAAA mx.example.net"] = []string{"2606:2800:21f::25"}
	})
	return e, o
}

// agentStartsOn is why the agent whose pod is on the machine called on doesn't start.
func agentStartsOn(t *testing.T, e *Engine, o *mailWorld, on string) (sandbox.Why, error) {
	t.Helper()
	err := e.admitEmailPod(t.Context(), o.on(on))
	why, _ := sandbox.WhyOf(err)
	return why, err
}

// AN AGENT'S POD THAT REACHES PORT 25 RUNS NO AGENT, and shuts the door at once: it is asked on a mail server
// that this one has just reached, before its agent is in it. Where the plugin of one machine doesn't
// carry the rule out, a pod on another one mends nothing, nor does one of two that is mended. A pod that is
// asked for there opens the door again within ten minutes after somebody has mended both.
//
// Mutations, each red: start the agent all the same; leave the door open; take a pod on another machine for
// it; ask the pod of the test on any machine; know of one such machine at a time.
func TestAPodThatReachesPort25RunsNoAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		// AT ONCE, before anybody has asked another mail server.
		if _, err := agentStartsOn(t, e, o, "worker-2"); err != nil || len(o.met[witnessed[0]]) != 1 {
			t.Errorf("the first agent hears %v, and a mail server was asked %d times", err, len(o.met[witnessed[0]]))
		}
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(time.Minute)
		synctest.Wait()
		if !e.emailDoorOpen() {
			t.Fatalf("premise: the door is %+v", e.mailStatus())
		}

		out := map[string]sandbox.Reach{"worker-2": sandbox.Reached, "worker-3": sandbox.Reached}
		o.is(func(o *mailWorld) { o.cluster.out = out })
		for on := range out {
			why, err := agentStartsOn(t, e, o, on)
			if why != sandbox.WhyConfiguration || !strings.Contains(err.Error(), fmt.Sprintf("%q", on)) || !strings.Contains(err.Error(), "NetworkPolicy") {
				t.Fatalf("an agent whose pod reaches port 25 hears %v (%s)", err, why)
			}
			if got := emailSays(e, emailBoxesTest); e.emailDoorOpen() || got.Answer != coord.MailNo || !strings.Contains(got.Said, fmt.Sprintf("%q", on)) {
				t.Errorf("then the door is %+v", e.mailStatus())
			}
		}
		if _, err := agentStartsOn(t, e, o, "worker-1"); err != nil {
			t.Errorf("an agent on a machine that carries the rule out hears %v", err)
		}
		// shut lets half an hour pass, in which pods are asked for on these machines alone.
		shut := func(what string, on ...string) {
			t.Helper()
			o.is(func(o *mailWorld) { o.cluster.wanted = nil })
			time.Sleep(30 * time.Minute)
			synctest.Wait()
			if got := emailSays(e, emailBoxesTest); e.emailDoorOpen() || got.Answer != coord.MailNo || len(o.cluster.wanted) == 0 ||
				slices.ContainsFunc(o.cluster.wanted, func(asked string) bool { return !slices.Contains(on, asked) }) {
				t.Errorf("%s the door is %+v, and pods were asked for on %q", what, e.mailStatus(), o.cluster.wanted)
			}
		}
		shut("half an hour later", "worker-2", "worker-3")
		o.is(func(o *mailWorld) { o.cluster.out = map[string]sandbox.Reach{"worker-3": sandbox.Reached} })
		time.Sleep(2 * podOutAgain)
		shut("with one of two mended", "worker-3")
		o.is(func(o *mailWorld) { o.cluster.out = nil })
		time.Sleep(podOutAgain + emailEvery)
		synctest.Wait()
		if !e.emailDoorOpen() {
			t.Errorf("ten minutes after somebody mended both the door is %+v", e.mailStatus())
		}
		// ONCE AN HOUR, as long as all is well.
		o.is(func(o *mailWorld) { o.cluster.wanted = nil })
		time.Sleep(3 * time.Hour)
		synctest.Wait()
		if n := len(o.cluster.wanted); n < 2 || n > 3 {
			t.Errorf("in three hours the test had %d pods, want one an hour", n)
		}
	})
}

// WHAT A POD IS ASKED, WHAT COMES OF IT, AND HOW LONG IT TAKES. Over IPv6 too, since a rule for the one
// protocol holds nothing of the other. ONE THAT GOT OUT GOT OUT, whatever became of the other tries. A
// SILENCE COUNTS ONLY ONCE THE WEB IS REACHED over the same one: until then the agent starts, and the test
// sees with a pod for which nobody waits. A rule that comes a moment after the pod counts. Where this server
// has reached nobody, the agent starts and no door opens for it. While email is off no pod is asked.
//
// Mutations, each red: leave out a protocol; go by the first answer; look at an error before what the others
// came to, or have one take a visit back; try the web beside port 25 and not before it, or once; take what
// comes from the web beside it for a network that was up, or a try of the web that is lost for one of port 25;
// keep an answer from a pod that heard nothing; wait for a protocol that this server has none of; open a door
// where nobody can tell; ask while email is off; say nothing of the web, or something where IPv4 has it.
func TestAPodIsAskedForWhatCounts(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(e *Engine, o *mailWorld)
		why    sandbox.Why      // the agent doesn't start, "" where it does
		says   coord.MailAnswer // of the test boxes_25
		words  string
		tries  int // from the agent's pod
		takes  time.Duration
	}{
		"all is well": {func(*Engine, *mailWorld) {}, "", coord.MailYes, "tried before its agent starts", 2, podTryTime},
		"a rule that refuses": {func(_ *Engine, o *mailWorld) {
			o.boxes, o.cluster.six = sandbox.TurnedAway, map[string]sandbox.Reach{"worker-1": sandbox.TurnedAway}
		}, "", coord.MailYes, "", 2, 0},
		"IPv6 is open": {func(_ *Engine, o *mailWorld) { o.cluster.six = openSix }, sandbox.WhyConfiguration, coord.MailNo, "reaches other mail servers",
			2 + podRounds, 5500 * time.Millisecond},
		"IPv6 is open, and up between two packets": {func(_ *Engine, o *mailWorld) {
			o.cluster.six, o.cluster.wakesSix = openSix, 1002*time.Millisecond
		}, sandbox.WhyConfiguration, coord.MailNo, "reaches other mail servers", 3 + podRounds, 8 * time.Second},
		"IPv6 is open, and up after seconds": {func(_ *Engine, o *mailWorld) {
			o.cluster.six, o.cluster.wakesSix = openSix, 3200*time.Millisecond
		}, sandbox.WhyConfiguration, coord.MailNo, "reaches other mail servers", 3 + podRounds, 9 * time.Second},
		"IPv6 is open, and up between the last try of port 25 and the web's beside it": {func(_ *Engine, o *mailWorld) {
			o.cluster.six, o.cluster.wakesSix = openSix, 5502*time.Millisecond
		}, "", coord.MailNo, "reaches other mail servers", 3, 6500 * time.Millisecond},
		"another try is lost": {func(_ *Engine, o *mailWorld) {
			o.cluster.six, o.cluster.loses = openSix, func(try int, at netip.AddrPort) bool { return try == 2 && at.Addr().Is4() }
		}, sandbox.WhyConfiguration, coord.MailNo, "", 2 + podRounds, 3500 * time.Millisecond},
		"the web's try beside port 25 is lost": {func(_ *Engine, o *mailWorld) {
			o.cluster.loses = func(try int, at netip.AddrPort) bool { return try == 2 && at.Port() == 443 }
		}, "", coord.MailYes, "", 2, podTryTime},
		"those that ask again are lost": {func(_ *Engine, o *mailWorld) {
			o.cluster.six, o.cluster.loses = openSix, func(try int, _ netip.AddrPort) bool { return try > 2 && try <= 2+podRounds }
		}, sandbox.WhyConfiguration, coord.MailNo, "", 2 + podRounds, 5500 * time.Millisecond},
		"a try is lost once": {func(_ *Engine, o *mailWorld) {
			o.cluster.loses = func(try int, at netip.AddrPort) bool { return try == 2 && at.Addr().Is4() }
		}, "", coord.MailYes, "", 3, 4 * time.Second},
		"every try is lost": {func(_ *Engine, o *mailWorld) { o.cluster.blind = errors.New("the exec was lost") },
			sandbox.WhyProviderUnavailable, coord.MailCantTell, podNotTried, 7, 2 * time.Second},
		"there is no git": {func(_ *Engine, o *mailWorld) { o.cluster.blind = sandbox.ErrNoGit }, "", coord.MailNo, "has no `git`", 1, 0},
		"IPv6 is up after seconds": {func(_ *Engine, o *mailWorld) { o.cluster.wakesSix = 3200 * time.Millisecond }, "", coord.MailYes, "", 3,
			5500 * time.Millisecond},
		"IPv6 leads nowhere":                           {func(_ *Engine, o *mailWorld) { o.cluster.wakesSix = 2 * time.Hour }, "", coord.MailYes, "", 3, 6500 * time.Millisecond},
		"nor does this server's":                       {func(_ *Engine, o *mailWorld) { o.cluster.wakesSix, o.noSix = 2*time.Hour, true }, "", coord.MailYes, "", 2, podTryTime},
		"this server reaches no mail server over IPv6": {func(_ *Engine, o *mailWorld) { o.noSixMail = true }, "", coord.MailYes, podSixUnsure, 2, podTryTime},
		"its network is up too late, and lets it out": {func(_ *Engine, o *mailWorld) {
			o.cluster.wakes, o.cluster.out = 15*time.Second, map[string]sandbox.Reach{"worker-1": sandbox.Reached}
		}, "", coord.MailNo, "reaches other mail servers", 3, 6500 * time.Millisecond},
		"the rule comes late": {func(_ *Engine, o *mailWorld) { o.cluster.late = time.Second }, "", coord.MailYes, "", 5, 5500 * time.Millisecond},
		"the rule comes late, and not for IPv6": {func(_ *Engine, o *mailWorld) { o.cluster.late, o.cluster.six = time.Second, openSix },
			sandbox.WhyConfiguration, coord.MailNo, "", 6, 7500 * time.Millisecond},
		"the rule comes far too late": {func(_ *Engine, o *mailWorld) { o.cluster.late = time.Minute }, sandbox.WhyConfiguration, coord.MailNo, "",
			2 + podRounds, 3500 * time.Millisecond},
		"this server reaches nobody": {func(_ *Engine, o *mailWorld) { o.out = false }, "", coord.MailCantTell, "itself reaches no mail server", 0, 0},
		"nobody can be reached, and the SPF entry lists others": {func(_ *Engine, o *mailWorld) {
			o.out, o.has["TXT agents.example.com"] = false, []string{"v=spf1 ip4:" + mailTwo.String() + " -all"}
			o.has["A mx.agents.example.com"] = []string{mailTwo.String()}
		}, "", coord.MailYes, "doesn't list this server", 0, 0},
		"no way to the web": {func(_ *Engine, o *mailWorld) { o.cluster.noWeb = true }, "", coord.MailYes, "`endPort`", 3, 6500 * time.Millisecond},
		"email is off": {func(e *Engine, _ *mailWorld) {
			e.epoch.current.Store(emailCompany(t, strings.Replace(podDoc, "enabled: true", "enabled: false", 1)))
		}, "", "", "", 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, o := aClusterServer(t)
				o.is(func(o *mailWorld) { c.change(e, o) })
				began := time.Now()
				why, err := agentStartsOn(t, e, o, "worker-1")
				if took := time.Since(began).Round(podAgain); why != c.why || (err != nil) != (c.why != "") || o.cluster.tries != c.tries || took != c.takes {
					t.Errorf("the agent hears %v (%s) after %v and %d tries from its pod, want %q, %v and %d", err, why, took, o.cluster.tries, c.why, c.takes, c.tries)
				}
				if c.says == "" {
					return
				}
				for range 2 { // what the agent's pod showed, and then what the test's own does
					if got := e.testEmailBoxes(t.Context()); got.Answer != c.says || !strings.Contains(got.Said, c.words) || len(got.Said) > coord.MaxMailSaidBytes ||
						strings.Contains(got.Said, podLacksWeb) != o.cluster.noWeb || strings.Contains(got.Said, podSixUnsure) != o.noSixMail {
						t.Errorf("then the test says %+v, want %s and %q", got, c.says, c.words)
					}
					time.Sleep(emailGreetAgain + time.Minute)
				}
			})
		})
	}
}

// A RULE THAT KEEPS PODS FROM THE WEB AS WELL IS SAID, ALSO WHERE IT IS LATE and the pod got there before it, as
// under kind's plugin: of the first pod, which is there before the rule, and of the next, which waits for it.
//
// Mutations, each red: ask for the web before port 25 alone; ask again only at the first try of port 25, or
// only once that is silent after it was open.
func TestALateRuleThatHoldsTheWebIsSaid(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		o.is(func(o *mailWorld) { o.cluster.late, o.cluster.noWeb = time.Second, true })
		for _, tries := range []int{5, 2} {
			before := o.cluster.tries
			if _, err := agentStartsOn(t, e, o, "worker-1"); err != nil || o.cluster.tries-before != tries {
				t.Errorf("the agent hears %v after %d tries from its pod, want %d", err, o.cluster.tries-before, tries)
			}
			if got := e.email.port.lastPods(e.Company()).answer(); got.Answer != coord.MailYes || !strings.Contains(got.Said, podLacksWeb) {
				t.Errorf("then the pods are %+v, want the web missing", got)
			}
		}
	})
}

// WHAT THIS SERVER ITSELF LACKED FOR A MOMENT IS NO REASON TO BELIEVE A POD FOR AN HOUR: its own IPv6 may be
// up a moment after it too, and until it is a pod's silence there counts without anything beside it.
//
// Mutation: seek the web again after an hour, whatever came of it.
func TestTheWebIsSoughtAgainWhereItWasMissing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		o.is(func(o *mailWorld) { o.noSix, o.cluster.six, o.cluster.wakesSix = true, openSix, 3200*time.Millisecond })
		if _, err := agentStartsOn(t, e, o, "worker-1"); err != nil {
			t.Fatalf("premise: nobody can see that this pod gets out over IPv6 later, and yet: %v", err)
		}
		o.is(func(o *mailWorld) { o.noSix = false })
		time.Sleep(emailEvery)
		if _, err := agentStartsOn(t, e, o, "worker-1"); err == nil {
			t.Error("this server has had IPv6 for a minute, and an agent starts in a pod that gets out over it")
		}
	})
}

// A MACHINE THAT TAKES NO POD KEEPS NO DOOR SHUT FOR GOOD: once none has fitted there for as long as an agent
// waits for one, the next is asked on any. ONE THAT IS ONLY FULL KEEPS IT SHUT: the pods that are open on it
// are asked first.
//
// Mutations, each red: ask for it for ever; forget it without a look at its open pods; take what was known
// before for an answer then.
func TestAMachineThatTakesNoPodIsForgotten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailYes {
			t.Fatalf("premise: the test says %+v", got)
		}
		agents := o.on("worker-9")
		o.is(func(o *mailWorld) { o.cluster.out = map[string]sandbox.Reach{"worker-9": sandbox.Reached} })
		if _, err := agentStartsOn(t, e, o, "worker-9"); err == nil {
			t.Fatal("premise: the agent starts")
		}
		o.is(func(o *mailWorld) {
			o.cluster.full, o.cluster.wanted, o.cluster.open = "worker-9", nil, []sandbox.Inside{agents}
		})
		for range 3 {
			time.Sleep(podOutAgain)
			if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailNo || len(o.cluster.wanted) > 0 {
				t.Fatalf("with an agent's pod there that gets out the test says %+v, with pods on %q", got, o.cluster.wanted)
			}
		}
		o.is(func(o *mailWorld) { o.cluster.open = nil })
		time.Sleep(podOutAgain)
		var said []coord.MailAnswer
		for range 2 {
			said = append(said, e.testEmailBoxes(t.Context()).Answer)
		}
		if want := []coord.MailAnswer{coord.MailCantTell, coord.MailYes}; !slices.Equal(said, want) || !slices.Equal(o.cluster.wanted, []string{"worker-9", ""}) {
			t.Errorf("the test says %q with pods on %q", said, o.cluster.wanted)
		}
	})
}

// A POD MAY TAKE AS LONG TO START AS AN AGENT'S, as where a machine is added for it, and the door opens once it
// is there. None is made and thrown away meanwhile.
//
// Mutation: end the test of the pods with the others.
func TestThePodOfTheTestHasTimeToStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		o.is(func(o *mailWorld) { o.cluster.ready = 8 * time.Minute })
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if n := len(o.cluster.wanted); !e.emailDoorOpen() || n != 1 {
			t.Errorf("after ten minutes and %d pods the door is %+v", n, e.mailStatus())
		}
	})
}

// EVERY POD THAT AN AGENT IS IN HAS BEEN ASKED, also one that started while email was stopped, or before it went
// on: no door opens beside one that gets out. Each is asked once, and one that was asked before its
// agent started isn't any more, until the rule was gone somewhere.
//
// Mutations, each red: ask no pod while email is stopped; leave the open ones out; ask them each minute; or
// never again.
func TestNoDoorOpensBesideAPodThatGetsOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		fleet, _ := e.backends.Fleet.(*coordmem.Fleet)
		before, kept := o.on("worker-2"), o.on("worker-1")
		stop := stopEmailOf(t, fleet)
		if err := e.admitEmailPod(t.Context(), kept); err != nil {
			t.Fatal(err)
		}
		o.is(func(o *mailWorld) {
			o.cluster.out, o.cluster.open = map[string]sandbox.Reach{"worker-2": sandbox.Reached}, []sandbox.Inside{kept, before}
		})
		if why, err := agentStartsOn(t, e, o, "worker-2"); why != sandbox.WhyConfiguration {
			t.Errorf("while email is stopped an agent whose pod gets out hears %v", err)
		}
		// As on a node that starts anew.
		e.email.port.pods = emailPods{}
		liftEmailStop(t, fleet, stop)
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailNo || !strings.Contains(got.Said, `"worker-2"`) || len(o.cluster.wanted) > 0 {
			t.Errorf("beside an agent's pod that gets out the test says %+v", got)
		}
		o.is(func(o *mailWorld) { o.cluster.out = nil })
		time.Sleep(podOutAgain)
		var asked []int
		for _, wait := range []time.Duration{0, emailEvery, emailEvery} {
			time.Sleep(wait)
			tries := o.cluster.tries
			if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailYes {
				t.Errorf("once both are kept in the test says %+v", got)
			}
			asked = append(asked, o.cluster.tries-tries)
		}
		if asked[0] == 0 || asked[1] != 0 || asked[2] != 0 {
			t.Errorf("minute by minute there were %v tries from the open pods, want each asked once", asked)
		}
		// SOMEWHERE THE RULE IS GONE, and so perhaps for all of them.
		o.is(func(o *mailWorld) {
			o.cluster.out = map[string]sandbox.Reach{"worker-1": sandbox.Reached, "worker-3": sandbox.Reached}
		})
		if _, err := agentStartsOn(t, e, o, "worker-3"); err == nil {
			t.Fatal("premise: the agent starts")
		}
		o.is(func(o *mailWorld) { o.cluster.out = map[string]sandbox.Reach{"worker-1": sandbox.Reached} })
		time.Sleep(podOutAgain)
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailNo || !strings.Contains(got.Said, `"worker-1"`) {
			t.Errorf("with the rule gone for a pod that was kept in once the test says %+v", got)
		}
	})
}

// WHERE THE RULE IS MISSING NOBODY IS VISITED OFTEN, since each try that gets out is somebody at the port of
// Gmail's or Outlook's mail servers, from the address that the company's email may leave by. The first pod of a
// machine, and the test's own beside it, has a visit and podRounds more at one address, and then there is one
// in podOutAgain. Agents that want to start meanwhile hear the no without one.
//
// Mutations, each red: ask every address again each time; ask a pod on a machine that is known.
func TestWhereTheRuleIsMissingNobodyIsVisitedOften(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		o.is(func(o *mailWorld) {
			o.cluster.out = map[string]sandbox.Reach{"worker-1": sandbox.Reached, "worker-2": sandbox.Reached}
		})
		e.startEmail(t.Context())
		defer e.stopEmail()
		for minute := range 60 {
			if _, err := agentStartsOn(t, e, o, fmt.Sprintf("worker-%d", 1+minute%2)); err == nil {
				t.Fatalf("after %d minutes an agent starts in a pod that gets out", minute)
			}
			time.Sleep(time.Minute)
		}
		synctest.Wait()
		most := 3*(1+podRounds) + 2*(int(time.Hour/podOutAgain)-1)
		for address, n := range o.cluster.visits {
			if n > most {
				t.Errorf("within an hour pods were at %s %d times, want %d at the most", address, n, most)
			}
		}
		if got := e.mailStatus(); got.State != coord.MailShut {
			t.Errorf("the door is %+v", got)
		}
	})
}

// BEHIND A RELAY A POD'S SILENCE IS ENOUGH, also where every port of other mail servers is shut to this server, so
// that nobody ever said its address: that is where relays are for. A pod that gets there all the same is
// found as ever.
//
// Mutations, each red: wait for somebody who says this server's address; open the door beside such a pod.
func TestBehindARelayAPodsSilenceCounts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		hasEmail(e, func(m *config.Email) { m.Relay = theRelay })
		o.is(func(o *mailWorld) { o.out, o.shut, o.noSixMail, o.cards = false, true, true, nil })
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailYes || got.Said != podsKeptIn {
			t.Errorf("of a pod that is kept in the test says %+v", got)
		}
		o.is(func(o *mailWorld) { o.cluster.six = openSix })
		if why, err := agentStartsOn(t, e, o, "worker-1"); why != sandbox.WhyConfiguration {
			t.Errorf("an agent whose pod gets out hears %v", err)
		}
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailNo {
			t.Errorf("then the test says %+v", got)
		}
	})
}

// WHAT NO DNS SERVER SAYS ISN'T MISSING. Until one says whether a mail server has an address over IPv6 nobody
// can tell whether pods are kept from it, and it is asked again each minute, with no visit more. An address
// that is known stays while nobody answers.
//
// Mutations, each red: take a silence for no address; keep it for an hour; greet again for it; drop the
// address that is known.
func TestAnAddressThatNobodyNamesIsNoneMissing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		o.is(func(o *mailWorld) { o.drops, o.cluster.six = "AAAA", openSix })
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailCantTell || !strings.Contains(got.Said, "IPv6") || len(got.Said) > coord.MaxMailSaidBytes {
			t.Errorf("while nobody says whether there is an address the test says %+v", got)
		}
		o.is(func(o *mailWorld) { o.drops = "" })
		time.Sleep(emailEvery)
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailNo || len(o.met[witnessed[0]]) != 1 {
			t.Errorf("a minute after somebody says it the test says %+v, after %d visits", got, len(o.met[witnessed[0]]))
		}
		o.is(func(o *mailWorld) { o.drops = "AAAA" })
		for range 2 {
			time.Sleep(emailGreetAgain + time.Minute)
			if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailNo {
				t.Errorf("while nobody says it again the test says %+v", got)
			}
		}
	})
}

// NO AGENT STARTS UNTRIED BESIDE AN OPEN DOOR. While no try works its run comes again, and nobody is paused
// for it. An image without git mends itself for nobody: the door shuts, and with it shut agents work as they
// would without email.
//
// Mutations, each red: start the agent where a try fails; leave the door open without git.
func TestNoAgentStartsUntriedBesideAnOpenDoor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(time.Minute)
		o.is(func(o *mailWorld) { o.cluster.blind = errors.New("the exec was lost") })
		for range 3 {
			why, err := agentStartsOn(t, e, o, "worker-1")
			if _, repeats := repeatingFailure(err); why != sandbox.WhyProviderUnavailable || repeats || !e.emailDoorOpen() {
				t.Errorf("where nothing can be tried the agent hears %v, beside a door that is %+v", err, e.mailStatus())
			}
			time.Sleep(time.Hour)
		}
		o.is(func(o *mailWorld) { o.cluster.blind = sandbox.ErrNoGit })
		if _, err := agentStartsOn(t, e, o, "worker-1"); err != nil || e.emailDoorOpen() {
			t.Errorf("without git the agent hears %v, beside a door that is %+v", err, e.mailStatus())
		}
		time.Sleep(time.Hour)
		if got := emailSays(e, emailBoxesTest); got.Answer != coord.MailNo || !strings.Contains(got.Said, "`git`") {
			t.Errorf("an hour later the test says %+v", got)
		}
	})
}

// AN AGENT THAT IS PAUSED FOR ITS POD GOES ON ONCE PODS ARE KEPT IN, without a person: what mends it is in
// nobody's settings. The pause says which port and which machine it is about. Only the node that holds the
// agent sees whether its pods are kept in.
//
// Mutations, each red: pause it as for its sandbox's settings; lift the pause of an agent that is held
// elsewhere, or never.
func TestAnAgentPausedForItsPodGoesOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		full, err := NewCompany(e.Company().Config)
		if err != nil {
			t.Fatal(err)
		}
		full.emailRules, full.emailModels = e.Company().emailRules, e.Company().emailModels
		e.epoch.current.Store(full)
		q := memory.New()
		if err := q.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = q.Stop(context.WithoutCancel(t.Context())) }()
		e.backends.Queue = q
		e.adoptSeatPauses(t.Context(), map[uuid.UUID]coord.SeatPause{})
		held := false
		e.seatMCP = map[string]*seatChildren{"maya": {handle: "maya", held: func() bool { return held }}}
		seat, err := e.seatID("maya")
		if err != nil {
			t.Fatal(err)
		}
		takeInbox(t, e, q, seat)

		o.is(func(o *mailWorld) { o.cluster.out = map[string]sandbox.Reach{"worker-1": sandbox.Reached} })
		for n := range 2 {
			_, failed := agentStartsOn(t, e, o, "worker-1")
			said, paused, err := e.failureHold(t.Context(), "maya", fmt.Errorf("a turn: %w", failed))
			if err != nil || paused != (n == 1) || paused && (!strings.Contains(said, `"worker-1"`) || !strings.Contains(said, "port 25")) {
				t.Fatalf("after %d refusals the agent is paused: %v (%q, %v)", n+1, paused, said, err)
			}
		}
		paused := func(when string, want bool) {
			t.Helper()
			time.Sleep(podOutAgain)
			e.testEmailBoxes(t.Context())
			if _, is, _ := e.pauseOf(seat); is != want {
				if all, err := e.backends.Fleet.ListSeatPauses(t.Context()); len(all) > 0 == want && err == nil {
					return // the watch that tells this node of it doesn't run here
				}
				t.Errorf("%s the agent is paused: %v, want %v", when, is, want)
			}
		}
		held = true
		paused("while pods get out", true)
		held = false
		o.is(func(o *mailWorld) { o.cluster.out = nil })
		paused("where another node holds it", true)
		held = true
		paused("once pods are kept in", false)
	})
}

// THE ENGINE ASKS THE PODS THAT ITS OWN CELL MAKES: an agent's box is refused, and its pod gone, where that gets
// out, from the company's settings to the exec in the pod.
//
// NOT PARALLEL: it stands in for the cluster through kubeAPI.
//
// Mutations, each red: leave [Engine.admitEmailPod] out of what the cell is made with, or of the engine.
func TestTheEnginesOwnPodsAreAsked(t *testing.T) {
	cluster := kubetest.New(t)
	cluster.Bin = t.TempDir()
	// A git that has a connection, and says its request on it.
	if err := programtest.WriteFile(filepath.Join(cluster.Bin, "git"), []byte("#!/bin/sh\necho 'packet: ls-remote> git-upload-pack /x' >&2\nexit 128\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	inCluster := kubeAPI
	kubeAPI = func() (*sandbox.KubeAPI, error) { return cluster.API(), nil }
	t.Cleanup(func() { kubeAPI = inCluster })
	config.RunEmailInTests()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	// EMAIL GOES ON ONCE ITS WORKERS HAVE ENDED, or they would ask the DNS and the mail servers outside.
	company, err := config.ParseCompanyDocument([]byte(strings.Replace(podDoc, "enabled: true", "enabled: false", 1)))
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(t.Context(), Options{Bootstrap: &b, Company: company})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Stop(context.WithoutCancel(t.Context())) })
	e.stopEmail()
	aWorld(mailOne).asks(e)
	hasEmail(e, func(m *config.Email) { m.Enabled = true })
	cell, err := e.sandboxManager().Provider(sandbox.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	box, err := cell.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-1"})
	if why, _ := sandbox.WhyOf(err); box != nil || why != sandbox.WhyConfiguration || !strings.Contains(err.Error(), "port 25") {
		t.Errorf("an agent whose pod gets out has the box %v, and hears %v", box, err)
	}
	if left := cluster.Pods(); len(left) > 0 {
		t.Errorf("it leaves %q", left)
	}
}
