package engine

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHETHER AN AGENT'S POD GETS OUT AT PORT 25. A container has its machine's network, so one try
// there says it of them all (emailport.go). What keeps a pod in is a rule of its cluster's, and that holds
// only where the network plugin of the machine that the pod is on carries it out. So EACH POD IS ASKED,
// once, before its agent starts: none that gets out has an agent in it. The test `boxes_25` has a pod of
// its own besides, since it has to have an answer before the first agent works.
//
// ON WHAT THIS SERVER HAS JUST REACHED ITSELF, over IPv4 and over IPv6, or a silence would prove
// nothing: there are clouds that shut port 25 for everybody. And beside it on the web's port 443. A
// NetworkPolicy leaves port 25 out by a range of ports on either side, and a plugin that doesn't know
// ranges keeps the pod from the web instead.

const (
	// podTryTime is what a connection from a pod has. Most rules drop what they keep in, so this is what
	// each pod takes longer to start. The kernel asks again after one second (RFC 6298, section 2), and
	// so either of two packets has a second for its answer, which comes from the other side of the
	// world in a third of one.
	podTryTime = 2 * time.Second

	// podAgain is when a pod that gets out is asked again, and twice as long after each further time. Some
	// plugins have the rule in force a moment after the pod is up: half a second where that was
	// measured (ADR-3957). After podRounds more it isn't the moment any more.
	podAgain  = 500 * time.Millisecond
	podRounds = 3

	// podTestTime is what the pod of the test itself has to be there. One that fits nowhere at the
	// moment says nothing, and an agent's wouldn't start either.
	podTestTime = time.Minute

	// webTime is what this server has to reach the web itself, which takes a tenth of a second.
	webTime = 5 * time.Second
)

// What the log says where agents' pods have port 25 shut and the web with it, and where they have the web;
// and where nothing can be tried from a pod, and where it can again.
const (
	podsWithoutWeb = "email_pod_without_web"
	podsWithWeb    = "email_pod_with_web"
	podNotTried    = "email_pod_not_tried"
	podTried       = "email_pod_tried"
)

// emailPods is what came of the last look from inside a pod.
type emailPods struct {
	// of is what the pods were made of, and at when.
	of *config.KubernetesSandbox
	at time.Time
	// said is the answer, the zero for none, and on the machine of the cluster that it is of.
	said coord.MailTest
	on   string
	// noWeb and failing are what the log last said of the web, and of a pod that couldn't be made.
	noWeb, failing string
	// web is where this server itself reached the web, nothing where it didn't, and sought when.
	web    netip.AddrPort
	sought time.Time
}

// emailPodLook is how far a pod came.
type emailPodLook struct{ out, noWeb bool }

// podWays is what a pod is tried on: every address at port 25 of the witnesses that have just taken a
// connection from this server, none where none has, and one of the web.
func (e *Engine) podWays(ctx context.Context, witnesses [len(emailWitnesses)]emailWitness) (mail []netip.AddrPort, web netip.AddrPort) {
	for _, w := range witnesses {
		for _, at := range w.at {
			if w.here() && at.IsValid() {
				mail = append(mail, netip.AddrPortFrom(at, 25))
			}
		}
	}
	if len(mail) == 0 {
		return nil, web
	}
	p := &e.email.port
	p.mu.Lock()
	last := p.pods
	p.mu.Unlock()
	if lately(last.sought) {
		return mail, last.web
	}
	world := e.emailOutside()
	for _, w := range emailWitnesses {
		at, err := hostAddress(ctx, world.names, w.domain+".")
		if to := netip.AddrPortFrom(at, 443); err == nil && world.web(ctx, to) {
			web = to
			break
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pods.web, p.pods.sought = web, time.Now()
	return mail, web
}

// reachesWeb is [emailWorld.web] from this machine.
func reachesWeb(ctx context.Context, to netip.AddrPort) bool {
	ctx, cancel := context.WithTimeout(ctx, webTime)
	defer cancel()
	conn, err := httpx.DialOffHost(ctx, "tcp4", to.String())
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// lookFromPod is how far pod comes with mail and web. A POD THAT GETS OUT IS ASKED AGAIN, since its rule may
// come a moment after it, and one that reaches nothing at all once more: some plugins keep a new pod
// from everything until they know its rules.
func lookFromPod(ctx context.Context, pod sandbox.Inside, mail []netip.AddrPort, web netip.AddrPort) (look emailPodLook, err error) {
	to := slices.Clone(mail)
	if web.IsValid() {
		to = append(to, web)
	}
	for round := 0; ; round++ {
		got, err := pod.Try(ctx, to, podTryTime)
		if err != nil {
			return emailPodLook{}, err
		}
		look = emailPodLook{out: slices.Contains(got[:len(mail)], sandbox.Reached), noWeb: web.IsValid() && got[len(mail)] != sandbox.Reached}
		if round == podRounds || !look.out && (!look.noWeb || round > 0) {
			return look, nil
		}
		if !sleepCtx(ctx, podAgain<<round) {
			return emailPodLook{}, ctx.Err()
		}
	}
}

// admitEmailPod is asked of each pod for a run, or for a check of what one wrote, before anything of
// theirs is in it ([sandbox.KubeBoxesOptions.Admit]). Only while the company has email. WHERE NOBODY CAN
// TELL THE AGENT STARTS: this server has reached no mail server itself, or the image has nothing to
// try with, which the test `boxes_25` says and opens no door for.
func (e *Engine) admitEmailPod(ctx context.Context, pod sandbox.Inside) error {
	c := e.Company()
	if e.emailOn() != nil || c.Config.Providers.Sandbox.Kubernetes == nil {
		return nil
	}
	witnesses, _ := e.email.port.known()
	if !slices.ContainsFunc(witnesses[:], func(w emailWitness) bool { return w.at[0].IsValid() }) {
		witnesses = e.greetWitnesses(ctx, c) // for the first time, just after a start
	}
	mail, web := e.podWays(ctx, witnesses)
	if len(mail) == 0 {
		return nil
	}
	look, err := lookFromPod(ctx, pod, mail, web)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		log.WarnContext(ctx, podNotTried, "error", err, "detail",
			"whether this agent's pod reaches port 25 can't be said, and the agent starts in it")
		return nil
	}
	said := e.podLooked(ctx, c, pod.On, look)
	if !look.out {
		return nil
	}
	e.foundEmailTest(ctx, emailBoxesTest, said)
	return sandbox.Because(sandbox.WhyConfiguration, errors.New(said.Said))
}

// podLooked keeps what a look from the pod on the machine called on came to, and is what the test says of
// it. WHAT GOT OUT ON ONE MACHINE ISN'T MENDED ON ANOTHER, whose plugin may be well, so that answer
// stands until a pod on the same one is kept in, or that one is gone.
func (e *Engine) podLooked(ctx context.Context, c *Company, on string, look emailPodLook) coord.MailTest {
	p := &e.email.port
	p.mu.Lock()
	defer p.mu.Unlock()
	of := c.Config.Providers.Sandbox.Kubernetes
	if last := p.pods; !look.out && last.said.Answer == coord.MailNo && last.on != "" && last.on != on && reflect.DeepEqual(last.of, of) {
		return last.said
	}
	now := coord.MailTest{Answer: coord.MailYes, Said: podsKeptIn}
	var noWeb error
	switch {
	case look.out:
		now = coord.MailTest{Answer: coord.MailNo, Said: fmt.Sprintf(podReachesPort25, on)}
	case look.noWeb:
		now.Said += " " + podLacksWeb
		noWeb = errors.New(podLacksWeb)
	}
	p.pods.noWeb = sayFailing(ctx, p.pods.noWeb, noWeb, podsWithoutWeb, podsWithWeb, "docs/concepts/email.md says which plugins do")
	p.pods.of, p.pods.at, p.pods.said, p.pods.on = of, time.Now(), now, on
	return now
}

// testEmailPods is the test `boxes_25` of agents' pods, from a pod of its own under the same rules. An
// agent's pod that was asked within the hour says it as well. One that got out is asked for again each
// minute, on the same machine of the cluster, so that whoever mends the rule sees it soon.
func (e *Engine) testEmailPods(ctx context.Context, c *Company, witnesses [len(emailWitnesses)]emailWitness) coord.MailTest {
	p := &e.email.port
	mail, web := e.podWays(ctx, witnesses)
	if len(mail) == 0 {
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's pod is kept from port 25 can't be said while " +
			"this server itself reaches no mail server there."}
	}
	p.mu.Lock()
	last := p.pods
	p.mu.Unlock()
	same := reflect.DeepEqual(last.of, c.Config.Providers.Sandbox.Kubernetes)
	if same && last.said.Answer == coord.MailYes && lately(last.at) {
		return last.said
	}
	on := ""
	if same && last.said.Answer == coord.MailNo {
		on = last.on
	}
	making, cancel := context.WithTimeout(ctx, podTestTime)
	defer cancel()
	var said coord.MailTest
	err := e.emailOutside().pod(making, c, on, func(ctx context.Context, pod sandbox.Inside) error {
		look, err := lookFromPod(ctx, pod, mail, web)
		if err == nil {
			said = e.podLooked(ctx, c, pod.On, look)
		}
		return err
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() == nil {
		p.pods.failing = sayFailing(ctx, p.pods.failing, err, podNotTried, podTried,
			"whether an agent's pod reaches port 25 can't be said, and no door for email opens; it is tried again every minute")
	}
	if err == nil {
		return said
	}
	if on != "" && making.Err() != nil {
		// THE MACHINE MAY BE GONE, and then no agent starts there any more. The next try is on any.
		p.pods.on = ""
	}
	return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's pod reaches port 25 can't be said: none could be " +
		"started to try it from. This server's log says why (`" + podNotTried + "`)."}
}

// tryFromPod is [emailWorld.pod] in this server's own cluster.
func tryFromPod(ctx context.Context, c *Company, on string, look sandbox.Admit) error {
	cell, ok := c.catalogue.ClosedPods()
	if !ok {
		return errors.New("engine: this node has nothing to make a pod with")
	}
	return cell.TryFromPod(ctx, on, look)
}

const (
	podsKeptIn = "No pod of an agent reaches other mail servers at port 25: each is tried before its agent starts."

	// podReachesPort25 is what a server says for a pod that gets out, and an agent's run that so has no
	// place to start in, with the name of the machine.
	podReachesPort25 = "An agent's pod on %q reaches other mail servers at port 25, so it could send email in your company's " +
		"name past every check. No agent starts in it. Keep the pods of `providers.sandbox.kubernetes` from that port with a " +
		"NetworkPolicy, and use a network plugin that carries it out: docs/concepts/email.md says how."

	podLacksWeb = "But an agent's pod reaches no web server at port 443 either, which this server does. Either the cluster's " +
		"network plugin doesn't know a range of ports in a NetworkPolicy (`endPort`), and so keeps agents from the web, or a " +
		"rule of your own does."
)
