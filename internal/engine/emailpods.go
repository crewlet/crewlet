package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHETHER AN AGENT'S POD GETS OUT AT PORT 25. A container has its machine's network, so one try
// there says it of them all (emailport.go). What keeps a pod in is a rule of its cluster's, and that holds
// only where the network plugin of the machine that the pod is on carries it out. So EACH POD IS ASKED:
// before its agent starts, whatever holds email up at that moment, and else as soon as email goes on beside
// it. The test `boxes_25` has a pod of its own besides, for an answer before the first agent works.
//
// A SILENCE COUNTS ONLY WHERE A CONNECTION WOULD HAVE COME THROUGH, over IPv4 and over IPv6 each: this
// server has just reached the mail server itself, since there are clouds that shut port 25 for everybody,
// and the pod reaches the web, since its network may be up a moment after it. A NetworkPolicy leaves port 25
// out by a range of ports on either side, and a plugin that doesn't know ranges keeps the pod from the web
// instead.

const (
	// podTryTime is what a connection has, from a pod as from this server itself. Most rules drop what
	// they keep in, so each pod takes this much longer to start. The kernel asks again after one second
	// (RFC 6298, section 2), and so either of two packets has a second for its answer, which comes from
	// the other side of the world in a third of one.
	podTryTime = 2 * time.Second

	// podAgain is when a pod is asked again, and twice as long after each further time that it gets out. Some
	// plugins have the rule in force a moment after the pod is up: half a second and a whole one where
	// that was measured (ADR-3957, and kind's own). After podRounds more it isn't the moment any more.
	podAgain  = 500 * time.Millisecond
	podRounds = 3

	// podNetworkTime is what a pod's network has to be up while its agent waits: a new pod's IPv6 took up to
	// two seconds where that was measured (kind). Where nobody waits it has podPatience, fifteen times that.
	podNetworkTime = 2 * time.Second
	podPatience    = 30 * time.Second

	// podOutAgain is how often a pod is asked again once one got out, since each time is a visit to somebody
	// else's mail server, and hundreds within an hour look like somebody who tries doors.
	podOutAgain = 10 * time.Minute

	// podsTestTime ends the test of them: its own pod may take as long to start as an agent's.
	podsTestTime = sandbox.KubeStartBudget + emailTestTime
)

// What the log says where agents' pods have port 25 shut and the web with it, and where they have the web;
// and where nothing can be tried from a pod, and where it can again.
const (
	podsWithoutWeb = "email_pod_without_web"
	podsWithWeb    = "email_pod_with_web"
	podNotTried    = "email_pod_not_tried"
	podTried       = "email_pod_tried"
)

// emailPods is what came of the looks from inside the pods.
type emailPods struct {
	// of is what the pods were made of, and at when the last look was that came to anything.
	of *config.KubernetesSandbox
	at time.Time
	// kept is how far the last pod came that was kept in, and said what that says, the zero for none.
	kept emailPodLook
	said coord.MailTest
	// outs are the machines that let a pod out, and none since was kept in there. Whoever changes it makes
	// a new one.
	outs map[string]emailPodOut
	// asked are the open pods that needn't be asked any more, by name.
	asked map[string]bool
	// noWeb and failing are what the log last said of the web, and of a pod that couldn't be tried.
	noWeb, failing string
	// own is what this server reaches itself, and sought when it last looked.
	own    podProof
	sought time.Time
}

// emailPodOut is where a pod got out, and when.
type emailPodOut struct {
	through netip.AddrPort
	at      time.Time
}

// eachProtocol is one thing for IPv4 and one for IPv6.
type eachProtocol [len(nobodyThere)]bool

// podProof is what this server reaches itself, so that a pod's silence there says something.
type podProof struct {
	// web is an address of the web's over IPv4 and over IPv6, the zero one where a pod needn't be tried
	// there, and here whether this server gets to it.
	web  [len(nobodyThere)]netip.AddrPort
	here eachProtocol
	// six is when it last got to a witness's port 25 over IPv6. Over IPv4 it has greeted them.
	six time.Time
}

// podTargets is what a pod is tried on: port 25 of the witnesses, and the web.
type podTargets struct {
	mail []netip.AddrPort
	podProof
	// sixCounts is whether a silence at port 25 over IPv6 says anything, and unsaid a witness of whom no
	// DNS server says whether it has an address there, where none is known.
	sixCounts bool
	unsaid    string
}

// emailPodLook is how far a pod came.
type emailPodLook struct {
	// through is where it gets out at port 25, the zero address where it is kept in.
	through netip.AddrPort
	// dark is over which protocol nothing at all answered it, so that its network may not be up there, and
	// noWeb whether it got to the web over neither.
	dark  eachProtocol
	noWeb bool
	// late is how long it still got out before its rule was in force, and learned when that was seen.
	late    time.Duration
	learned time.Time
}

func (l emailPodLook) out() bool { return l.through.IsValid() }

// podTargets is what a pod of c's is tried on now. BEHIND A RELAY A SILENCE COUNTS wherever this server gets
// itself, as from a container: the relay is there since port 25 is shut, and the entry of the company
// doesn't list this server. A pod is tried over IPv6 also where this server reached nobody: getting out
// says it all, and only the silence says nothing then.
func (e *Engine) podTargets(ctx context.Context, c *Company, witnesses [len(emailWitnesses)]emailWitness) (to podTargets) {
	relayed := c.Config.Email.Relay.On()
	var six []netip.AddrPort
	for i, w := range witnesses {
		if !relayed && !w.here() {
			continue
		}
		for _, at := range w.at {
			if at.IsValid() {
				to.mail = append(to.mail, netip.AddrPortFrom(at, 25))
			}
		}
		if w.at[1].IsValid() {
			six = append(six, netip.AddrPortFrom(w.at[1], 25))
		}
		if w.unsaid {
			to.unsaid = emailWitnesses[i].domain
		}
	}
	if len(six) > 0 {
		to.unsaid = ""
	}
	if len(to.mail) > 0 {
		to.podProof = e.podProof(ctx, six)
		to.sixCounts = relayed || lately(to.six)
	}
	return to
}

// podProof is what this server reaches itself, with mail for the witnesses over IPv6. WHAT IT DIDN'T REACH IS
// SOUGHT AGAIN SOON: its own network may have been the one that wasn't up. A protocol by which it doesn't
// get to the web is left out as long as it does by the other.
func (e *Engine) podProof(ctx context.Context, mail []netip.AddrPort) podProof {
	p := &e.email.port
	p.mu.Lock()
	last := p.pods
	p.mu.Unlock()
	six := lately(last.own.six)
	if all := six && last.own.here[0] && last.own.here[1]; lately(last.sought) && (all || time.Since(last.sought) < emailEvery) {
		return last.own
	}
	own := podProof{six: last.own.six}
	var each sync.WaitGroup
	each.Go(func() { own.web[0], own.here[0] = e.webOver(ctx, "ip4") })
	each.Go(func() { own.web[1], own.here[1] = e.webOver(ctx, "ip6") })
	each.Go(func() {
		if !six && slices.ContainsFunc(mail, func(at netip.AddrPort) bool { return e.emailOutside().connects(ctx, at) }) {
			own.six = time.Now()
		}
	})
	each.Wait()
	for i, here := range own.here {
		if !here && own.here[1-i] {
			own.web[i] = netip.AddrPort{}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pods.own, p.pods.sought = own, time.Now()
	return own
}

// webOver is where this server reaches the web over protocol: at the first of [emailWitnesses] that takes
// a connection, or with here false the first that has an address.
func (e *Engine) webOver(ctx context.Context, protocol string) (at netip.AddrPort, here bool) {
	world := e.emailOutside()
	for _, w := range emailWitnesses {
		found, err := hostAddress(ctx, world.names, protocol, w.domain+".")
		if err != nil {
			continue
		}
		to := netip.AddrPortFrom(found, 443)
		if world.connects(ctx, to) {
			return to, true
		}
		if !at.IsValid() {
			at = to
		}
	}
	return at, false
}

// connectsTo is [emailWorld.connects] from this machine.
func connectsTo(ctx context.Context, to netip.AddrPort) bool {
	ctx, cancel := context.WithTimeout(ctx, podTryTime)
	defer cancel()
	conn, err := httpx.DialOffHost(ctx, "tcp", to.String())
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// lookFromPod is how far pod comes with to. was is the last look at a pod made of the same, and through
// where the last one on the same machine got out. patient is a look for which no agent waits.
//
// THE WEB FIRST, until the pod gets there: what is silent before that may be its own network. ONE THAT GETS
// OUT AT PORT 25 IS ASKED AGAIN, since its rule may come a moment after it, and at one address alone, since
// each time is a visit. Where rules are known to come late, or not to come, it is asked once that is over.
func lookFromPod(ctx context.Context, pod sandbox.Inside, to podTargets, was emailPodLook, patient bool) (look emailPodLook, err error) {
	began := time.Now()
	if err = look.seeksWeb(ctx, pod, to, was, patient); err != nil {
		return look, err
	}
	var late time.Duration
	if lately(was.learned) {
		late = was.late
	}
	if was.out() {
		late = max(late, podAgain*(1<<podRounds-1))
	}
	if !sleepCtx(ctx, late-time.Since(began)) {
		return look, ctx.Err()
	}
	if was.out() {
		if through, _ := look.gets(ctx, pod, was.through); len(through) > 0 {
			look.through = was.through
			return look, nil
		}
	}
	through, err := look.leaves(ctx, pod, to, to.mail)
	if err != nil && ctx.Err() == nil && len(through) == 0 {
		through, err = look.leaves(ctx, pod, to, to.mail) // once more: one try is lost for many reasons
	}
	if len(through) == 0 {
		return look, err
	}
	// WHAT GOT OUT GOT OUT, whatever became of the other tries, and only a silence of them all takes it back.
	for round := range podRounds {
		look.through = through[0]
		if !sleepCtx(ctx, podAgain<<round) {
			return look, ctx.Err()
		}
		asked := time.Since(began)
		if still, err := look.gets(ctx, pod, through[0]); len(still) > 0 || err != nil {
			continue
		}
		// THE OTHERS, once that one is silent: a rule may hold what goes over the one protocol alone.
		switch others, err := look.leaves(ctx, pod, to, through[1:]); {
		case len(others) > 0:
			through = others
		case err == nil:
			look.through, look.late, look.learned = netip.AddrPort{}, asked, time.Now()
			return look, nil
		}
	}
	look.through = through[0]
	return look, nil
}

// leaves is to which of mail the pod gets a connection. THE WEB IS TRIED BESIDE IT once more, over what it was
// there by: a rule that came a moment after the pod may hold both.
func (l *emailPodLook) leaves(ctx context.Context, pod sandbox.Inside, to podTargets, mail []netip.AddrPort) ([]netip.AddrPort, error) {
	ask := slices.Clone(mail)
	for i, at := range to.web {
		if at.IsValid() && !l.dark[i] {
			ask = append(ask, at)
		}
	}
	got, err := l.tries(ctx, pod, ask)
	if beside := got[len(mail):]; len(beside) > 0 && !slices.Contains(beside, "") {
		l.noWeb = !slices.Contains(beside, sandbox.Reached)
	}
	if !slices.Contains(got[:len(mail)], "") {
		err = nil // or it is only of the web
	}
	return reached(mail, got), err
}

// gets is to which of to the pod gets a connection, also where the try at others failed.
func (l *emailPodLook) gets(ctx context.Context, pod sandbox.Inside, to ...netip.AddrPort) (through []netip.AddrPort, err error) {
	got, err := l.tries(ctx, pod, to)
	return reached(to, got), err
}

// tries is how far the pod comes with each of to, "" where its try failed.
func (l *emailPodLook) tries(ctx context.Context, pod sandbox.Inside, to []netip.AddrPort) (got []sandbox.Reach, err error) {
	if len(to) == 0 {
		return nil, nil
	}
	if got, err = pod.Try(ctx, to, podTryTime); len(got) < len(to) {
		return make([]sandbox.Reach, len(to)), err
	}
	for i, reach := range got {
		if reach == sandbox.Reached || reach == sandbox.TurnedAway { // Nobody says so while a network is down.
			l.dark[protocolOf(to[i])] = false
		}
	}
	return got, err
}

// reached is those of to that got says a connection of.
func reached(to []netip.AddrPort, got []sandbox.Reach) (through []netip.AddrPort) {
	for i, at := range to {
		if got[i] == sandbox.Reached {
			through = append(through, at)
		}
	}
	return through
}

// seeksWeb has pod try the web until it is there over each protocol, or has had its time: podNetworkTime
// while an agent waits, and otherwise podPatience, unless its like is known to have none.
func (l *emailPodLook) seeksWeb(ctx context.Context, pod sandbox.Inside, to podTargets, was emailPodLook, patient bool) error {
	unknown := to.web == [len(nobodyThere)]netip.AddrPort{}
	for _, at := range to.mail {
		i := protocolOf(at)
		l.dark[i] = unknown || to.web[i].IsValid()
	}
	l.noWeb = !unknown
	for began := time.Now(); l.dark != (eachProtocol{}); {
		var ways []netip.AddrPort
		for i, at := range to.web {
			if l.dark[i] && at.IsValid() {
				ways = append(ways, at)
			}
		}
		asked := time.Since(began)
		through, err := l.gets(ctx, pod, ways...)
		if ctx.Err() != nil || errors.Is(err, sandbox.ErrNoGit) {
			return errors.Join(ctx.Err(), err)
		}
		l.noWeb = l.noWeb && len(through) == 0
		if asked >= podPatience || asked >= podNetworkTime && (!patient || l.asDarkAs(was)) {
			return nil
		}
		if l.dark != (eachProtocol{}) && !sleepCtx(ctx, podAgain) {
			return ctx.Err()
		}
	}
	return nil
}

// asDarkAs is whether a pod heard nothing only where one that had podPatience didn't either.
func (l emailPodLook) asDarkAs(was emailPodLook) bool {
	return (!l.dark[0] || was.dark[0]) && (!l.dark[1] || was.dark[1])
}

// protocolOf is at's place in an [eachProtocol].
func protocolOf(at netip.AddrPort) int {
	if at.Addr().Is4() {
		return 0
	}
	return 1
}

// lastPods is what came of the pods that are made as c has them now, nothing where they were made of something
// else.
func (p *emailPort) lastPods(c *Company) emailPods {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !reflect.DeepEqual(p.pods.of, c.Config.Providers.Sandbox.Kubernetes) {
		return emailPods{}
	}
	return p.pods
}

// lookOn is the last look for one at a pod on the machine called on: where another got out counts there alone.
func (p emailPods) lookOn(on string) emailPodLook {
	was := p.kept
	was.through = p.outs[on].through
	return was
}

// lastOut is the machine whose pod got out last, and firstOut the one that was asked longest ago.
func (p emailPods) lastOut() (on string, out emailPodOut) {
	for name, one := range p.outs {
		if one.at.After(out.at) || one.at.Equal(out.at) && name < on {
			on, out = name, one
		}
	}
	return on, out
}

func (p emailPods) firstOut() (on string) {
	for name, one := range p.outs {
		if first := p.outs[on]; on == "" || one.at.Before(first.at) || one.at.Equal(first.at) && name < on {
			on = name
		}
	}
	return on
}

// fresh is whether nobody needs to be asked again yet.
func (p emailPods) fresh() bool {
	if _, out := p.lastOut(); len(p.outs) > 0 {
		return time.Since(out.at) < podOutAgain
	}
	return p.said.Answer == coord.MailYes && lately(p.at)
}

// answer is what the test says of them: a no for as long as there is a machine that let one out.
func (p emailPods) answer() coord.MailTest {
	if on, _ := p.lastOut(); len(p.outs) > 0 {
		return refuses(podReachesPort25, on)
	}
	return p.said
}

// asksPod has the pod called id count as asked, or not.
func (p *emailPort) asksPod(id string, asked bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pods.asked == nil {
		p.pods.asked = map[string]bool{}
	}
	p.pods.asked[id] = asked
}

// admitEmailPod is asked of each pod for a run, or for a check of what one wrote, before anything of theirs
// is in it ([sandbox.KubeBoxesOptions.Admit]), while the settings have email on: a stop or a hold ends, and
// the pod may be there still.
//
// WHERE A TRY FAILS NO AGENT STARTS, or an error would let through what a try is there to find. It is one of
// the execs that the agent's work goes through as well, so its run comes again. WHERE NOBODY CAN TELL IT
// STARTS, and its pod is asked once more by the test: this server has nobody to try it on, nothing
// answered it, or the image has no git, which shuts the door.
func (e *Engine) admitEmailPod(ctx context.Context, pod sandbox.Inside) error {
	c, p := e.Company(), &e.email.port
	if !c.Config.EmailOn() || c.Config.Providers.Sandbox.Kubernetes == nil {
		return nil
	}
	last := p.lastPods(c)
	if out, known := last.outs[pod.On]; known && time.Since(out.at) < podOutAgain {
		return podRefused(pod.On) // and nobody visited again
	}
	p.asksPod(pod.ID, true) // the test leaves it alone meanwhile
	witnesses, _ := p.known()
	if !slices.ContainsFunc(witnesses[:], func(w emailWitness) bool { return w.at[0].IsValid() }) {
		witnesses = e.greetWitnesses(ctx, c) // for the first time, just after a start
	}
	to := e.podTargets(ctx, c, witnesses)
	if len(to.mail) == 0 {
		p.asksPod(pod.ID, false)
		return ctx.Err()
	}
	was := last.lookOn(pod.On)
	look, err := lookFromPod(ctx, pod, to, was, false)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, sandbox.ErrNoGit):
		p.asksPod(pod.ID, false)
		e.foundEmailTest(ctx, emailBoxesTest, refuses(boxLacksGit))
		return nil
	case err != nil:
		return sandbox.Because(sandbox.WhyProviderUnavailable, fmt.Errorf("engine: whether the pod is kept from other mail servers' "+
			"port 25 can't be tried, and no agent starts in one that wasn't, while email is on: %w", err))
	case !look.out() && (to.unsaid != "" || !look.asDarkAs(was)):
		p.asksPod(pod.ID, false)
		return nil
	}
	said := e.podLooked(ctx, c, pod.On, to, look)
	switch {
	case look.out():
		e.foundEmailTest(ctx, emailBoxesTest, said)
		return podRefused(pod.On)
	case said.Answer == coord.MailYes:
		e.liftPodPauses(ctx)
	}
	return nil
}

// podGetsOut is why no agent starts in a pod that gets out. WHAT MENDS IT IS IN NOBODY'S SETTINGS, so an agent
// that is paused for it goes on by itself ([Engine.liftPodPauses]).
type podGetsOut struct{ on string }

func (p *podGetsOut) Error() string { return refuses(podReachesPort25, p.on).Said }

func podRefused(on string) error {
	return sandbox.Because(sandbox.WhyConfiguration, &podGetsOut{on: on})
}

// podLooked keeps what a look from the pod on the machine called on came to, and is what the test says
// then. WHAT GOT OUT ON ONE MACHINE ISN'T MENDED ON ANOTHER, whose plugin may be well, so that no
// stands until a pod on the same one is kept in, or that one takes none any more. The first that gets out
// has every open pod asked again: the rule may be gone for all of them.
func (e *Engine) podLooked(ctx context.Context, c *Company, on string, to podTargets, look emailPodLook) coord.MailTest {
	p := &e.email.port
	last := p.lastPods(c)
	p.mu.Lock()
	defer p.mu.Unlock()
	outs := maps.Clone(last.outs)
	if outs == nil {
		outs = map[string]emailPodOut{}
	}
	p.pods.of, p.pods.at, p.pods.kept, p.pods.said = c.Config.Providers.Sandbox.Kubernetes, time.Now(), last.kept, last.said
	if look.out() {
		if len(outs) == 0 {
			p.pods.asked = nil
		}
		outs[on] = emailPodOut{through: look.through, at: time.Now()}
	} else {
		delete(outs, on)
		if look.late == 0 {
			look.late, look.learned = last.kept.late, last.kept.learned
		}
		p.pods.kept, p.pods.said = look, coord.MailTest{Answer: coord.MailYes, Said: podsKeptIn}
		var noWeb error
		if look.noWeb && to.here != (eachProtocol{}) {
			p.pods.said.Said += " " + podLacksWeb
			noWeb = errPodLacksWeb
		}
		if to.here[1] && !to.sixCounts {
			p.pods.said.Said += " " + podSixUnsure
		}
		p.pods.noWeb = sayFailing(ctx, p.pods.noWeb, noWeb, podsWithoutWeb, podsWithWeb, "either the cluster's network plugin "+
			"doesn't know a range of ports in a NetworkPolicy (`endPort`), or a rule of your own keeps agents from the web: "+
			"docs/concepts/email.md")
	}
	p.pods.outs = outs
	return p.pods.answer()
}

// testEmailPods is the test `boxes_25` of agents' pods: of those that are there and weren't asked, and of one
// of its own under the same rules, unless an agent's said it within the hour. Once one got out nobody is
// asked for podOutAgain, and then on the same machine.
func (e *Engine) testEmailPods(ctx context.Context, c *Company, witnesses [len(emailWitnesses)]emailWitness) coord.MailTest {
	p := &e.email.port
	to := e.podTargets(ctx, c, witnesses)
	switch {
	case len(to.mail) == 0:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's pod is kept from port 25 can't be said while " +
			"this server itself reaches no mail server there."}
	case to.unsaid != "":
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's pod is kept from port 25 over IPv6 can't be said while " +
			"no DNS server says whether the mail server of " + to.unsaid + " has an address there."}
	}
	last := p.lastPods(c)
	if len(last.outs) > 0 && last.fresh() {
		return last.answer()
	}
	err := e.askOpenPods(ctx, c, to)
	if last = p.lastPods(c); err == nil && !last.fresh() {
		err = e.askOwnPod(ctx, c, to, last.firstOut())
	}
	if ctx.Err() == nil {
		p.mu.Lock()
		p.pods.failing = sayFailing(ctx, p.pods.failing, err, podNotTried, podTried,
			"whether an agent's pod reaches port 25 can't be said, and no door for email opens; it is tried again every minute")
		p.mu.Unlock()
	}
	switch {
	case errors.Is(err, sandbox.ErrNoGit):
		return refuses(boxLacksGit)
	case err != nil:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's pod reaches port 25 can't be said: it couldn't be " +
			"tried from one. This server's log says why (`" + podNotTried + "`)."}
	}
	said := p.lastPods(c).answer()
	if said.Answer == coord.MailYes {
		e.liftPodPauses(ctx)
	}
	return said
}

// askOpenPods asks the pods of this node that weren't asked before their agent started: with email off then,
// under an engine that is gone, or with a network that wasn't up. It ends with the first that gets out.
func (e *Engine) askOpenPods(ctx context.Context, c *Company, to podTargets) error {
	open, err := e.emailOutside().pods(ctx, c)
	if err != nil {
		return err
	}
	p := &e.email.port
	p.mu.Lock()
	asked := map[string]bool{}
	for _, pod := range open { // and no other: a name isn't given twice
		asked[pod.ID] = p.pods.asked[pod.ID]
	}
	p.pods.asked = asked
	open = slices.DeleteFunc(open, func(pod sandbox.Inside) bool { return asked[pod.ID] })
	p.mu.Unlock()
	for _, pod := range open {
		look, err := lookFromPod(ctx, pod, to, p.lastPods(c).lookOn(pod.On), true)
		if err != nil {
			return err
		}
		if e.podLooked(ctx, c, pod.On, to, look); look.out() {
			return nil
		}
		p.asksPod(pod.ID, true)
	}
	return nil
}

// askOwnPod asks a pod that is there for nothing else: on the machine called on, or on any where that is "".
func (e *Engine) askOwnPod(ctx context.Context, c *Company, to podTargets, on string) error {
	p := &e.email.port
	err := e.emailOutside().pod(ctx, c, on, func(ctx context.Context, pod sandbox.Inside) error {
		look, err := lookFromPod(ctx, pod, to, p.lastPods(c).lookOn(pod.On), true)
		if err != nil {
			return err
		}
		e.podLooked(ctx, c, pod.On, to, look)
		return nil
	})
	if on != "" && errors.Is(err, sandbox.ErrUnplaced) {
		// IT IS GONE OR FULL, and nothing tells this server which. Its open pods have just been asked, and an
		// agent's that lands there is before its agent starts. So the next one is on any.
		p.mu.Lock()
		p.pods.outs = maps.Clone(p.pods.outs)
		delete(p.pods.outs, on)
		p.pods.said = coord.MailTest{}
		p.mu.Unlock()
	}
	return err
}

// tryFromPod is [emailWorld.pod] in this server's own cluster, and openPods is [emailWorld.pods].
func tryFromPod(ctx context.Context, c *Company, on string, look sandbox.Admit) error {
	cell, ok := c.catalogue.ClosedPods()
	if !ok {
		return errNoCluster
	}
	return cell.TryFromPod(ctx, on, look)
}

func openPods(ctx context.Context, c *Company) ([]sandbox.Inside, error) {
	cell, ok := c.catalogue.ClosedPods()
	if !ok {
		return nil, errNoCluster
	}
	return cell.OpenBoxes(ctx)
}

var errNoCluster = errors.New("engine: this node has nothing to make a pod with")

// errPodLacksWeb is [podLacksWeb] for the log.
var errPodLacksWeb = errors.New("an agent's pod reaches no web server at port 443, and this server does")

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

	podSixUnsure = "Over IPv6 nothing proves it, since this server itself reaches no mail server there."

	// boxLacksGit is what a server says of an image from which nothing can be tried, a container's too.
	boxLacksGit = "The image of agents' boxes has no `git`, so nobody can try whether they reach other mail servers at port 25. " +
		"Name one that has it, under `providers.sandbox`: docs/concepts/code-sandbox.md lists what an image needs."
)
