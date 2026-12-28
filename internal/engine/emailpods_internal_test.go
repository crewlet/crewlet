package engine

import (
	"cmp"
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// podDoc is the settings of [emailDoc] with agents' commands in pods.
var podDoc = strings.Replace(emailDoc, "    default_run_in: container\n    local: {image: ghcr.io/example/box:1}\n",
	"    default_run_in: kubernetes\n    kubernetes: {image: ghcr.io/example/box:1, namespace: boxes}\n", 1)

// aCluster is the machines of a cluster in a [mailWorld]. A pod comes as far with port 25 as the world's
// boxes do, unless the machine that it is on says otherwise.
type aCluster struct {
	// out is how far a pod comes with port 25, by its machine, and six is that over IPv6.
	out, six map[string]sandbox.Reach
	// noWeb is that no pod gets to the web, late how many looks get out before the rule is in force, and
	// blind why nothing can be tried from a pod.
	noWeb bool
	late  int
	blind error
	// gone is a machine that the cluster has no more. The test's own pods go to worker-1 unless they ask
	// for another, which wanted has, "" for any.
	gone   string
	wanted []string
	// looks is how often a pod was asked.
	looks int
}

// on is a pod on the machine called name, as its cell hands it on.
func (o *mailWorld) on(name string) sandbox.Inside {
	return sandbox.Inside{On: name, Try: func(ctx context.Context, to []netip.AddrPort, within time.Duration) ([]sandbox.Reach, error) {
		got, waits, blind := make([]sandbox.Reach, len(to)), false, error(nil)
		o.is(func(o *mailWorld) {
			c := &o.cluster
			for i, at := range to {
				switch {
				case at.Port() == 443 && !c.noWeb, at.Port() == 25 && c.looks < c.late:
					got[i] = sandbox.Reached
				case at.Port() == 25 && at.Addr().Is4():
					got[i] = cmp.Or(c.out[name], o.boxes)
				case at.Port() == 25:
					got[i] = cmp.Or(c.six[name], sandbox.Unanswered)
				default:
					got[i] = sandbox.Unanswered
				}
				waits = waits || got[i] == sandbox.Unanswered
			}
			c.looks++
			blind = c.blind
		})
		if blind != nil {
			return nil, blind
		}
		if waits {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(within): //fixedwait:simulated a rule that drops what a pod sends, on the case's bubble clock
			}
		}
		return got, nil
	}}
}

// pod is [emailWorld.pod] in this cluster.
func (o *mailWorld) pod(ctx context.Context, _ *Company, on string, look sandbox.Admit) error {
	var gone bool
	var broken error
	o.is(func(o *mailWorld) {
		o.cluster.wanted = append(o.cluster.wanted, on)
		gone, broken = on != "" && on == o.cluster.gone, o.broken
	})
	switch {
	case broken != nil:
		return broken
	case gone: // The scheduler has no machine for it, for as long as anybody waits.
		<-ctx.Done()
		return ctx.Err()
	}
	return look(ctx, o.on(cmp.Or(on, "worker-1")))
}

// aClusterServer is [aMailServer] whose agents work in pods, each of which a rule keeps from port 25.
//
//fixedwait:bubble
func aClusterServer(t *testing.T) (*Engine, *mailWorld) {
	t.Helper()
	e, o := aMailServerOf(t, coordmem.NewFleet(), "node-a", podDoc)
	o.is(func(o *mailWorld) {
		o.boxes = sandbox.Unanswered
		o.has["A gmail.com"], o.has["AAAA mx.example.net"] = []string{elsewhere.String()}, []string{"2606:2800:21f::25"}
	})
	return e, o
}

// AN AGENT'S POD THAT REACHES PORT 25 RUNS NO AGENT, and shuts the door at once: it is asked on a mail server
// that this one has just reached, before its agent is in it. Where the plugin of one machine doesn't
// carry the rule out, a pod on another one mends nothing, and a pod that is asked for on the first
// opens the door again within the minute after somebody has mended it. A pod that is kept in starts two
// seconds later than it would, and has its agent.
//
// Mutations, each red: start the agent all the same; leave the door open; take a pod on another machine for
// it; ask the pod of the test on any machine.
func TestAPodThatReachesPort25RunsNoAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		// starts is why the agent whose pod is on the machine called on doesn't start.
		starts := func(on string) error {
			t.Helper()
			began := time.Now()
			err := e.admitEmailPod(t.Context(), o.on(on))
			if took := time.Since(began); err == nil && took != podTryTime {
				t.Errorf("an agent on %s starts %v later, want %v", on, took, podTryTime)
			}
			return err
		}
		// AT ONCE, before anybody has asked another mail server.
		if err := starts("worker-2"); err != nil || len(o.met[witnessed[0]]) != 1 {
			t.Errorf("the first agent hears %v, and a mail server was asked %d times", err, len(o.met[witnessed[0]]))
		}
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(time.Minute)
		synctest.Wait()
		if !e.emailDoorOpen() {
			t.Fatalf("premise: the door is %+v", e.mailStatus())
		}

		o.is(func(o *mailWorld) { o.cluster.out = map[string]sandbox.Reach{"worker-2": sandbox.Reached} })
		err := starts("worker-2")
		if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration || !strings.Contains(err.Error(), `"worker-2"`) ||
			!strings.Contains(err.Error(), "NetworkPolicy") {
			t.Fatalf("an agent whose pod reaches port 25 hears %v (%s)", err, why)
		}
		if got := emailSays(e, emailBoxesTest); e.emailDoorOpen() || got.Answer != coord.MailNo || got.Said != err.Error() {
			t.Errorf("then the door is %+v", e.mailStatus())
		}
		if err := starts("worker-1"); err != nil {
			t.Errorf("an agent on a machine that carries the rule out hears %v", err)
		}
		o.is(func(o *mailWorld) { o.cluster.wanted = nil })
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if got := emailSays(e, emailBoxesTest); e.emailDoorOpen() || got.Answer != coord.MailNo || len(o.cluster.wanted) == 0 ||
			slices.ContainsFunc(o.cluster.wanted, func(on string) bool { return on != "worker-2" }) {
			t.Errorf("ten minutes later the door is %+v, and pods were asked for on %q", e.mailStatus(), o.cluster.wanted)
		}
		o.is(func(o *mailWorld) { o.cluster.out = nil })
		time.Sleep(emailEvery + 10*time.Second)
		synctest.Wait()
		if !e.emailDoorOpen() {
			t.Errorf("a minute after somebody mended the rule the door is %+v", e.mailStatus())
		}
		// ONCE AN HOUR, as long as all is well.
		o.is(func(o *mailWorld) { o.cluster.wanted = nil })
		time.Sleep(3 * time.Hour)
		if n := len(o.cluster.wanted); n < 2 || n > 3 {
			t.Errorf("in three hours the test had %d pods, want one an hour", n)
		}
	})
}

// WHAT A POD IS ASKED, AND WHAT COMES OF IT. Over IPv6 too, since a rule for the one protocol holds nothing of
// the other. A rule that comes a moment after the pod counts. Where this server has reached nobody, or
// nothing can be tried, nobody can tell: the agent starts, and no door opens for it. While email
// is off no pod is asked. And a pod that is kept from the web as well as from port 25 has its agent, and
// somebody is told that the rule isn't understood.
//
// Mutations, each red: leave out a protocol; go by the first answer; refuse where nobody can tell, or open a
// door; ask while email is off; say nothing of the web.
func TestAPodIsAskedForWhatCounts(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(e *Engine, o *mailWorld)
		starts bool
		says   coord.MailAnswer // of the test boxes_25
		words  string
		looks  int // at the agent's pod
	}{
		"all is well":         {func(*Engine, *mailWorld) {}, true, coord.MailYes, "tried before its agent starts", 1},
		"a rule that refuses": {func(_ *Engine, o *mailWorld) { o.boxes = sandbox.TurnedAway }, true, coord.MailYes, "", 1},
		"IPv6 is open": {func(_ *Engine, o *mailWorld) {
			o.cluster.six = map[string]sandbox.Reach{"worker-1": sandbox.Reached}
		}, false, coord.MailNo, "reaches other mail servers", 1 + podRounds},
		"the rule comes late":        {func(_ *Engine, o *mailWorld) { o.cluster.late = 2 }, true, coord.MailYes, "", 3},
		"this server reaches nobody": {func(_ *Engine, o *mailWorld) { o.out = false }, true, coord.MailCantTell, "itself reaches no mail server", 0},
		"nobody can be reached, and the SPF entry lists others": {func(_ *Engine, o *mailWorld) {
			o.out, o.has["TXT agents.example.com"] = false, []string{"v=spf1 ip4:" + mailTwo.String() + " -all"}
			o.has["A mx.agents.example.com"] = []string{mailTwo.String()}
		}, true, coord.MailYes, "doesn't list this server", 0},
		"nothing to try with": {func(_ *Engine, o *mailWorld) { o.cluster.blind = errors.New("sh: git: not found") }, true, coord.MailCantTell, podNotTried, 1},
		"no way to the web":   {func(_ *Engine, o *mailWorld) { o.cluster.noWeb = true }, true, coord.MailYes, "`endPort`", 2},
		"email is off": {func(e *Engine, _ *mailWorld) {
			e.epoch.current.Store(emailCompany(t, strings.Replace(podDoc, "enabled: true", "enabled: false", 1)))
		}, true, "", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, o := aClusterServer(t)
				o.is(func(o *mailWorld) { c.change(e, o) })
				err := e.admitEmailPod(t.Context(), o.on("worker-1"))
				if (err == nil) != c.starts || o.cluster.looks != c.looks {
					t.Errorf("the agent hears %v, after %d looks at its pod, want %d", err, o.cluster.looks, c.looks)
				}
				if c.says == "" {
					return
				}
				for range 2 { // what the agent's pod showed, and then what the test's own does
					if got := e.testEmailBoxes(t.Context()); got.Answer != c.says || !strings.Contains(got.Said, c.words) || len(got.Said) > coord.MaxMailSaidBytes {
						t.Errorf("then the test says %+v, want %s and %q", got, c.says, c.words)
					}
					o.is(func(o *mailWorld) { o.cluster.late = 0 })
					time.Sleep(emailGreetAgain + time.Minute)
				}
			})
		})
	}
}

// A MACHINE THAT IS GONE KEEPS NO DOOR SHUT FOR GOOD: one whose pod got out, and that the cluster has no more,
// takes no pod that asks for it, and the next one is asked on any.
//
// Mutation: ask for the one that is gone for ever.
func TestAMachineThatIsGoneIsForgotten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aClusterServer(t)
		o.is(func(o *mailWorld) { o.cluster.out = map[string]sandbox.Reach{"worker-9": sandbox.Reached} })
		if err := e.admitEmailPod(t.Context(), o.on("worker-9")); err == nil {
			t.Fatal("premise: the agent starts")
		}
		o.is(func(o *mailWorld) { o.cluster.gone = "worker-9" })
		var said []coord.MailAnswer
		for range 2 {
			said = append(said, e.testEmailBoxes(t.Context()).Answer)
		}
		if want := []coord.MailAnswer{coord.MailCantTell, coord.MailYes}; !slices.Equal(said, want) || !slices.Equal(o.cluster.wanted, []string{"worker-9", ""}) {
			t.Errorf("the test says %q with pods on %q", said, o.cluster.wanted)
		}
	})
}
