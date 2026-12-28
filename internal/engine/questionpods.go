package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/words"
)

// ASK CREWLET'S BOX IN THE CLUSTER IS A POD (ADR-3957), which takes seconds to come up and to
// be found closed, where a container takes a fraction of one. SO ONE STANDS READY for the next
// question once somebody has Ask Crewlet open or has asked, on each node that hears of it: a
// box proves itself closed to the engine that made it, and no other could give it a run.
//
// IT COSTS ROOM THAT NOBODY USES YET, so it goes when nobody asks any more, and as soon as the
// company may have no box beside it: an agent's run may be waiting for that room.

const (
	// questionPodWait is how long a question waits for its box, from when that was begun. A
	// pod whose image is on its machine is up and found closed within some three seconds, also
	// where the cluster closes its network only after its start (ADR-3957's measurement).
	questionPodWait = 5 * time.Second

	// questionPodMade bounds the making of one, which goes on for a later question. A pod has
	// ten minutes to be ready, for a machine that the cluster adds and the image that this
	// fetches, and its cell says then why it was not.
	questionPodMade = 11 * time.Minute

	// questionPodIdle is how long one stands after the last question, or the last word that
	// one is on its way: a dashboard says so again after five minutes, while somebody types.
	questionPodIdle = 10 * time.Minute

	// questionPodLooks is how often a standing one is weighed against the room it takes.
	questionPodLooks = 30 * time.Second

	// questionPodNames bounds the lookup of what must not answer in a box. A name that has no
	// address by then is reached by a proxy alone, whose own is looked up beside it.
	questionPodNames = 2 * time.Second
)

var (
	errPodInMaking = errors.New("the one for it is still being made")
	errNoPodRoom   = errors.New("every box that the company may have in its cluster is in use")
)

// podSpec is what a box in the cluster is made with, whose pod lasts so long at most.
type podSpec struct {
	cell  *sandbox.KubeBoxes
	needs harness.BoxNeeds
	lasts time.Duration
}

// has reports whether a box made with s is from cell and has all that needs says.
func (s *podSpec) has(cell *sandbox.KubeBoxes, needs harness.BoxNeeds) bool {
	lacks := func(have, want []string) bool {
		return slices.ContainsFunc(want, func(one string) bool { return !slices.Contains(have, one) })
	}
	return s != nil && s.cell == cell && !lacks(s.needs.Dirs, needs.Dirs) && !lacks(s.needs.Apart, needs.Apart)
}

// podBox is a box that stands, as a [boxrun.Box] does.
type podBox interface {
	harness.OpenBox
	Gone() <-chan struct{}
	Close()
}

// questionPod is a box, from when its making is begun until it is gone.
type questionPod struct {
	spec  *podSpec
	begun time.Time
	// giveUp ends its making, or its standing.
	giveUp context.CancelFunc

	// made is closed once there is box, or err says why there is none.
	made chan struct{}
	box  podBox
	err  error

	// held is that a question waits for it or its run has it, which ends it then.
	held bool
}

// done reports whether its making is over.
func (p *questionPod) done() bool {
	select {
	case <-p.made:
		return true
	default:
		return false
	}
}

// questionPods keeps one box in the cluster ready for this node's next question.
type questionPods struct {
	// open makes a box, and room is [sandbox.ErrNoRoom] where the company may have no more
	// than there are.
	open func(ctx context.Context, of *podSpec) (podBox, error)
	room func(ctx context.Context, of *podSpec) error
	// life is the node's, and keeping what its teardown waits for.
	life    func() context.Context
	keeping *sync.WaitGroup

	mu sync.Mutex
	// spec is what the company in force has its boxes made with, nil where it has none here.
	spec *podSpec
	// next is the box that the next question gets, and asked when one last came or was said
	// to be on its way.
	next  *questionPod
	asked time.Time
	// rest is until when none is made ahead, and what questions are told till then, "" where
	// each tries for itself.
	rest boxRest
}

func newQuestionPods(e *Engine) *questionPods {
	return &questionPods{life: e.teardownSignal, keeping: &e.preparing,
		open: func(ctx context.Context, of *podSpec) (podBox, error) {
			return e.openQuestionPod(ctx, of, net.DefaultResolver.LookupNetIP)
		},
		room: func(ctx context.Context, of *podSpec) error { return of.cell.Room(ctx) }}
}

// follow has boxes made with spec from now on, nil for none. The one that stands is another
// revision's, and goes.
func (q *questionPods) follow(spec *podSpec) {
	if q == nil {
		return // an engine that [New] did not finish
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.next != nil {
		q.next.giveUp()
	}
	q.spec, q.next, q.rest = spec, nil, boxRest{}
	q.makeAhead()
}

// take is a box for a question's run, which ends it. IT WAITS ONLY SO LONG: one that is not
// ready by then is there for a later question.
func (q *questionPods) take(ctx context.Context, cell *sandbox.KubeBoxes, needs harness.BoxNeeds) (harness.OpenBox, error) {
	p, err := q.claim(cell, needs)
	if err != nil {
		return nil, err
	}
	late := time.NewTimer(time.Until(p.begun.Add(questionPodWait)))
	defer late.Stop()
	select {
	case <-p.made:
	case <-late.C:
	case <-ctx.Done():
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case !p.done():
		p.held = false
		if q.next == nil && p.spec == q.spec {
			q.next = p
		} else {
			p.giveUp()
		}
		return nil, errPodInMaking
	case p.err != nil:
		return nil, p.err
	}
	q.makeAhead()
	return p.box, nil
}

// claim is the box that is there or being made for the next question, else one begun for this
// one.
func (q *questionPods) claim(cell *sandbox.KubeBoxes, needs harness.BoxNeeds) (*questionPod, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.asked = time.Now()
	p := q.next
	switch {
	case p != nil && p.spec.has(cell, needs):
		q.next = nil
	case q.rest.why != "" && q.asked.Before(q.rest.until):
		return nil, errors.New(q.rest.why)
	case q.spec.has(cell, needs):
		p = q.begin(q.spec)
	default:
		// A question that began under another revision is answered from its own.
		p = q.begin(&podSpec{cell: cell, needs: needs, lasts: cell.MaxRun()})
	}
	p.held = true
	return p, nil
}

// expect has a box made for a question that is on its way: somebody has Ask Crewlet open.
func (q *questionPods) expect() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.asked = time.Now()
	q.makeAhead()
}

// makeAhead has a box made for the next question, where one may come soon. Under the lock, as
// begin is.
func (q *questionPods) makeAhead() {
	if q.spec != nil && q.next == nil && time.Since(q.asked) < questionPodIdle && !time.Now().Before(q.rest.until) {
		q.next = q.begin(q.spec)
	}
}

// begin has a box made with spec.
//
//nolint:contextcheck // it is the node's: one that a question did not wait for is there for the next
func (q *questionPods) begin(spec *podSpec) *questionPod {
	ctx, giveUp := context.WithCancel(q.life())
	p := &questionPod{spec: spec, begun: time.Now(), giveUp: giveUp, made: make(chan struct{})}
	if ctx.Err() != nil {
		// The teardown waits for what was begun before it, and nothing is after it.
		p.err = errors.New("this server is going down")
		close(p.made)
		return p
	}
	q.keeping.Go(func() { q.keep(ctx, p) })
	return p
}

// keep makes p, and ends it once it has stood for nobody.
func (q *questionPods) keep(ctx context.Context, p *questionPod) {
	defer p.giveUp()
	if !q.isHeld(p) && q.full(ctx, p.spec) && q.leave(p) {
		return
	}
	making, cancel := context.WithTimeout(ctx, questionPodMade)
	box, err := q.open(making, p.spec)
	cancel()
	q.settle(ctx, p, box, err)
	if err != nil {
		return
	}
	look := time.NewTicker(questionPodLooks)
	defer look.Stop()
	for stands := true; stands; {
		select {
		case <-ctx.Done():
			stands = false
		case <-box.Gone():
			stands = false
			if !q.isHeld(p) {
				// Ended by the cluster, which may end the next as soon.
				q.pause()
			}
		case <-look.C:
			stands = !q.spent(p) && !q.full(ctx, p.spec)
		}
	}
	if q.leave(p) {
		box.Close()
	}
}

// settle is what came of p's making. Where that failed it is said once, and questions do
// without for a while; for want of room each finds out for itself.
func (q *questionPods) settle(ctx context.Context, p *questionPod, box podBox, err error) {
	rest := boxRest{}
	if err != nil {
		rest.until = time.Now().Add(questionBoxRest)
	}
	switch {
	case err == nil || ctx.Err() != nil:
	case errors.Is(err, sandbox.ErrNoRoom):
		err = errNoPodRoom
	default:
		why := whyNoBox(err)
		log.WarnContext(ctx, "assistant_box_not_made", "cell", string(config.PlacementKubernetes), "error", why, "detail",
			"Ask Crewlet answers without a shell of its own, and tries again with a question after a minute")
		rest.why = "the last one could not be made: " + why
		err = errors.New(rest.why)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	p.box, p.err = box, err
	close(p.made)
	if err != nil && q.next == p {
		q.next = nil
	}
	// One that was given up, or another revision's, says nothing of the next.
	if p.spec == q.spec && ctx.Err() == nil {
		q.rest = rest
	}
}

func (q *questionPods) isHeld(p *questionPod) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return p.held
}

// leave has no question get p any more, and reports whether it is its keeper's to end.
func (q *questionPods) leave(p *questionPod) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.next == p {
		q.next = nil
		q.makeAhead()
	}
	return !p.held
}

// spent reports whether p has stood for long enough: nobody has asked for a while, or a run
// would no longer have half of what its pod may last.
func (q *questionPods) spent(p *questionPod) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return p.held || time.Since(q.asked) >= questionPodIdle || time.Since(p.begun) >= p.spec.lasts/2
}

// full reports whether the company may have no more boxes than there are.
func (q *questionPods) full(ctx context.Context, of *podSpec) bool {
	if !errors.Is(q.room(ctx, of), sandbox.ErrNoRoom) {
		return false
	}
	q.pause()
	return true
}

// pause has none made ahead for a while.
func (q *questionPods) pause() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.rest = boxRest{until: time.Now().Add(questionBoxRest)}
}

// questionPodSpec is what a box in the cluster has to have for whichever entry of Ask
// Crewlet's model answers c's next question here, nil where none has one there.
func (e *Engine) questionPodSpec(c *Company) *podSpec {
	cell, ok := c.catalogue.ClosedPods()
	if !ok || !e.profile.RunsIngress() || !e.profile.RunsSeats() {
		return nil
	}
	spec := &podSpec{cell: cell, lasts: cell.MaxRun()}
	for _, key := range c.Config.AssistantBoxes(config.PlacementKubernetes) {
		entry, ok := c.Helpers[key].(*harness.Provider)
		if !ok {
			continue
		}
		// One that cannot have a box says so to its question.
		if needs, err := entry.BoxNeeds(assistant.BoxDir); err == nil {
			spec.needs.Dirs = append(spec.needs.Dirs, needs.Dirs...)
			spec.needs.Apart = append(spec.needs.Apart, needs.Apart...)
		}
	}
	if len(spec.needs.Dirs) == 0 {
		return nil
	}
	for _, all := range []*[]string{&spec.needs.Dirs, &spec.needs.Apart} {
		slices.Sort(*all)
		*all = slices.Compact(*all)
	}
	return spec
}

// openQuestionPod makes a box in the cluster. IT HAS A NETWORK, WHICH ONLY THE NAMESPACE'S
// POLICY CLOSES, so it gets a run once it has tried from within it what none may reach: where
// the entries' calls go, and this company's engine.
func (e *Engine) openQuestionPod(ctx context.Context, of *podSpec, lookup addressLookup) (podBox, error) {
	unreached, err := addressesOf(ctx, slices.Concat(of.needs.Apart, hostPorts(e.bridge.Reaches(false))), lookup)
	if err != nil {
		return nil, err
	}
	box, err := boxrun.Open(ctx, func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		return of.cell.RunClosed(ctx, closedQuestionSpec(of.needs.Dirs), argv, stdin, stdout, stderr)
	}, executor.BoxHelper, unreached)
	if err != nil {
		return nil, err
	}
	return box, nil
}

// hostPorts is where each of urls is served, for one that is set.
func hostPorts(urls ...string) []string {
	var out []string
	for _, raw := range urls {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			port := cmp.Or(u.Port(), map[string]string{"https": "443"}[u.Scheme], "80")
			out = append(out, net.JoinHostPort(u.Hostname(), port))
		}
	}
	return out
}

// addressLookup is [net.Resolver.LookupNetIP].
type addressLookup func(ctx context.Context, network, host string) ([]netip.Addr, error)

// addressesOf are the addresses of names, each host:port, as lookup knows them. ONE ON THE
// LOOPBACK IS LEFT OUT, which in a box is the box's own. An error is that there is none: a box
// that has nothing to try cannot show that it is closed.
func addressesOf(ctx context.Context, names []string, lookup addressLookup) ([]netip.AddrPort, error) {
	ctx, cancel := context.WithTimeout(ctx, questionPodNames)
	defer cancel()
	found := make([][]netip.AddrPort, len(names))
	var looks sync.WaitGroup
	for i, name := range names {
		looks.Go(func() {
			host, service, err := net.SplitHostPort(name)
			port, bad := strconv.ParseUint(service, 10, 16)
			if err != nil || bad != nil {
				return
			}
			ips, _ := lookup(ctx, "ip", host)
			for _, ip := range ips {
				if ip = ip.Unmap(); !ip.IsLoopback() && !ip.IsUnspecified() {
					found[i] = append(found[i], netip.AddrPortFrom(ip, uint16(port)))
				}
			}
		})
	}
	looks.Wait()
	out := slices.Concat(found...)
	if len(out) == 0 {
		return nil, fmt.Errorf("this server knows no address by which a box could show that it is closed (it looked up %s)",
			cmp.Or(words.And(names), "none"))
	}
	return out, nil
}
