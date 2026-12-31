package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/references"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// countingClaim is a duty's claim and give-back that count their calls. The
// claim answers NOT HELD, so a turn stops there and needs no real inputs.
type countingClaim struct{ asked, gaveBack atomic.Int64 }

func (c *countingClaim) claim(context.Context) (bool, error) {
	c.asked.Add(1)
	return false, nil
}

func (c *countingClaim) giveBack(context.Context) (bool, error) {
	c.gaveBack.Add(1)
	return true, nil
}

// wrongCopyNode is an engine whose verdict on its copies finds the named
// domain's wrong and every other domain's in service.
func wrongCopyNode(domain string) *Engine {
	e := &Engine{backends: &Backends{}}
	withCore(e)
	e.epoch.current.Store(onOurs(true, false, false))
	e.native.Store(&native{trackerReader: &worklet.Reader{}})
	e.local = localWith(e, time.Now, func(context.Context, *core) copyVerdict {
		return wrongOn(domain)
	})
	return e
}

// everyRegisteredLog is a state log running every registered domain, as the
// trim walks it.
func everyRegisteredLog() *stateLog {
	var runs []*runningLog
	for _, d := range registeredDomains() {
		runs = append(runs, &runningLog{domain: d, spec: d.Stream()})
	}
	return &stateLog{logs: newLogSet(runs)}
}

// trimCounts is every registered domain, in the register's order, whose
// evictions (it claims identity) or anchors the trim counts from this node's
// rows. Read off the register, since the set grows with each such domain.
func trimCounts() []string {
	var out []string
	for _, d := range registeredDomains() {
		if d.ClaimsIdentity() || statelog.WritesAnchors(d.Stream()) {
			out = append(out, d.Name())
		}
	}
	return out
}

// carryEvictions is every registered domain whose log says whom it evicted.
func carryEvictions() []string {
	var out []string
	for _, d := range registeredDomains() {
		if d.ClaimsIdentity() {
			out = append(out, d.Name())
		}
	}
	return out
}

// collectorReferences is the collector's references as the engine builds them,
// from the declared tables over every estate a data node offers
// ([collectorEstates]).
func collectorReferences(t *testing.T) collect.References {
	t.Helper()
	refs, err := collect.Sources(references.All, collectorEstates()...)
	if err != nil {
		t.Fatalf("the collector's references: %v", err)
	}
	return refs
}

// A DUTY DECLINES WHILE A COPY IT DECIDES FROM IS OUT OF SERVICE — ADR-0079.
//
// A node whose copy of a domain the duty decides from is out of service does
// not claim it and GIVES IT BACK, so a node whose copies serve takes it at its
// next tick rather than after the lease's TTL; a wrong copy of a domain the
// duty does not read costs it nothing.
func TestADutyDeclinesWhileACopyItDecidesFromIsOutOfService(t *testing.T) {
	t.Parallel()
	refs := collectorReferences(t)
	duties := map[string]struct {
		decidesFrom []string
		turn        func(t *testing.T, e *Engine, claim *countingClaim)
	}{
		"the trim": {
			decidesFrom: trimCounts(),
			turn: func(t *testing.T, e *Engine, claim *countingClaim) {
				r := onDutysClock(&retention{state: everyRegisteredLog(), nodeID: "node-a", claim: claim.claim,
					giveBack: claim.giveBack, copies: e.copyOutOfService})
				r.tick(t.Context())
			},
		},
		"the object collector": {
			// Every domain a Required table is declared in, the executor
			// log's sealed sessions (ADR-0073) and the files of agents'
			// emails among them.
			decidesFrom: []string{trackerName, codeName, artifactsdomain.Domain{}.Name(),
				assistantdomain.Domain{}.Name(), executordomain.Domain{}.Name(),
				emaildomain.Domain{}.Name()},
			turn: func(t *testing.T, e *Engine, claim *countingClaim) {
				e.collectorTurn(t.Context(), claim.claim,
					newCollectorDuty(nil, copiesNamedBy(refs), claim.giveBack))
			},
		},
		"the nodes' removals": {
			decidesFrom: carryEvictions(),
			turn: func(t *testing.T, e *Engine, claim *countingClaim) {
				d, records := (&removalFleet{}).duty()
				d.claim, d.giveBack, d.declines = claim.claim, claim.giveBack, e.declinesRemovals
				asksFor(t, records, nil, "node-c")
				if _, err := d.look(t.Context()); err != nil {
					t.Fatal(err)
				}
			},
		},
		"the renewal of the fleet's keys": {
			decidesFrom: []string{iamdomain.Domain{}.Name(), accessdomain.Domain{}.Name()},
			turn: func(t *testing.T, e *Engine, claim *countingClaim) {
				e.backends.Keys = fleetKeysOn(t, coordmem.NewFleet(), fileWith("k1"))
				d := &keysRenewal{claimedDuty: claimedDuty{of: fleetKeysDecline, every: fleetKeysLook, claim: claim.claim,
					giveBack: claim.giveBack, declines: e.declinesKeys}, waits: &e.keysWaits}
				if _, err := d.look(t.Context()); err != nil {
					t.Fatal(err)
				}
			},
		},
		"the code-retention duty": {
			decidesFrom: []string{codeName},
			turn: func(t *testing.T, e *Engine, claim *countingClaim) {
				d := &codeRetentionDuty{claim: claim.claim, giveBack: claim.giveBack,
					copies:  e.copyOutOfService,
					renewal: newDutyRenewal(codeRetentionDutyName, codeRetentionDutyTTL)}
				d.turn(t.Context())
			},
		},
	}
	for name, duty := range duties {
		for _, d := range registeredDomains() {
			domain := d.Name()
			t.Run(name+"/"+domain, func(t *testing.T) {
				t.Parallel()
				claim := &countingClaim{}
				duty.turn(t, wrongCopyNode(domain), claim)
				decides := slices.Contains(duty.decidesFrom, domain)
				switch asked, gaveBack := claim.asked.Load(), claim.gaveBack.Load(); {
				case decides && asked != 0:
					t.Fatalf("%s claimed its duty %d time(s) on a node whose %s copy is "+
						"out of service — it decides from that domain's rows", name, asked, domain)
				case decides && gaveBack != 1:
					t.Fatalf("%s declined and gave its duty back %d time(s), want once — "+
						"left to lapse, the lease keeps it from every node for its TTL",
						name, gaveBack)
				case !decides && asked != 1:
					t.Fatalf("%s claimed its duty %d time(s) on a node whose %s copy is "+
						"out of service, want once — it reads nothing of that domain", name, asked, domain)
				case !decides && gaveBack != 0:
					t.Fatalf("%s gave its duty back over a copy it does not read", name)
				}
			})
		}
	}
}

// EVERY DUTY NAMES THE DOMAINS IT DECIDES FROM, each a registered domain: the
// trim every log whose evictions or anchors it counts, the collector every
// domain whose rows name its objects. One missed is a copy nobody asks the
// verdict of.
func TestEveryDutyNamesTheDomainsItDecidesFrom(t *testing.T) {
	t.Parallel()
	registered := registeredNames()
	counted := trimCounts()
	if trim := (onDutysClock(&retention{state: everyRegisteredLog()})).decidesFrom(); !slices.Equal(trim, counted) {
		t.Errorf("the trim decides from %v, want the logs whose evictions or "+
			"anchors it counts, %v", trim, counted)
	}
	// A LOG THAT WRITES ANCHORS AND CLAIMS NO IDENTITY (no registered domain
	// yet): the trim still counts its anchors, so decides from its copy.
	anchored := anchorsWithoutIdentity{worklet.Domain{}}
	only := &stateLog{logs: newLogSet([]*runningLog{{domain: anchored, spec: anchored.Stream()}})}
	if trim := (onDutysClock(&retention{state: only})).decidesFrom(); !slices.Equal(trim, []string{anchored.Name()}) {
		t.Errorf("the trim decides from %v over a log that writes anchors and claims "+
			"no identity, want %s — it counts that log's anchors from this node's rows",
			trim, anchored.Name())
	}

	var named []string
	for _, estate := range collectorEstates() {
		named = append(named, estate.Name())
	}
	if collector := copiesNamedBy(collectorReferences(t)); !sameNames(collector, named) {
		t.Errorf("the collector decides from %v, want the domains whose rows name objects, %v",
			collector, named)
	}

	// THE CODE-RETENTION DUTY reads what is due and what a purge removes
	// from the code log's rows alone.
	retention := (&codeRetentionDuty{}).decidesFrom()
	if want := []string{codeName}; !slices.Equal(retention, want) {
		t.Errorf("the code-retention duty decides from %v, want %v", retention, want)
	}

	for duty, names := range map[string][]string{
		"collector": named, "code-retention": retention,
	} {
		for _, name := range names {
			if !slices.Contains(registered, name) {
				t.Errorf("the %s duty decides from %q, which is no registered domain", duty, name)
			}
		}
	}
}

// anchorsWithoutIdentity is a domain whose log writes arbitration anchors and
// which claims no identity.
type anchorsWithoutIdentity struct{ statelog.Domain }

func (anchorsWithoutIdentity) ClaimsIdentity() bool { return false }

// sameNames is whether two lists name the same domains, in any order.
func sameNames(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// A DECLINED DUTY IS ANNOUNCED ONCE, AND SO IS ITS RESUMPTION, which names
// the domain it waited on: a turn declining as the last one did says nothing.
func TestADeclinedDutyIsAnnouncedOnceAndResumes(t *testing.T) {
	t.Parallel()
	var verdict atomic.Pointer[copyVerdict]
	set := func(v copyVerdict) { verdict.Store(&v) }
	set(wrongOn(codeName))
	e := &Engine{backends: &Backends{}}
	withCore(e)
	e.epoch.current.Store(onOurs(true, false, false))
	e.native.Store(&native{trackerReader: &worklet.Reader{}})
	e.local = localWith(e, time.Now, func(context.Context, *core) copyVerdict { return *verdict.Load() })
	rejudge := func() {
		e.local.mu.Lock()
		e.local.slot = verdictSlot{}
		e.local.mu.Unlock()
	}
	var mu sync.Mutex
	var logs bytes.Buffer
	claim := &countingClaim{}
	d := &codeRetentionDuty{claim: claim.claim, copies: e.copyOutOfService,
		renewal: newDutyRenewal(codeRetentionDutyName, codeRetentionDutyTTL)}
	d.declines.log = slog.New(slog.NewJSONHandler(&lockedWriter{mu: &mu, w: &logs}, nil))
	lines := func() map[string][]string {
		mu.Lock()
		defer mu.Unlock()
		out := map[string][]string{}
		scanner := bufio.NewScanner(bytes.NewReader(logs.Bytes()))
		for scanner.Scan() {
			var line struct{ Msg, Domain string }
			if err := json.Unmarshal(scanner.Bytes(), &line); err == nil {
				out[line.Msg] = append(out[line.Msg], line.Domain)
			}
		}
		return out
	}

	for range 2 {
		d.turn(t.Context())
	}
	if got := lines(); !slices.Equal(got["code_retention_duty_declined"], []string{codeName}) ||
		len(got["code_retention_duty_resumed"]) != 0 {
		t.Fatalf("two declined turns logged %v, want one decline naming %s", got, codeName)
	}
	if claim.asked.Load() != 0 {
		t.Fatal("a declined turn claimed the duty")
	}

	set(soundCopy())
	rejudge()
	d.turn(t.Context())
	if got := lines(); !slices.Equal(got["code_retention_duty_resumed"], []string{codeName}) ||
		len(got["code_retention_duty_declined"]) != 1 {
		t.Fatalf("the turn after the copy recovered logged %v, want one resumption naming %s",
			got, codeName)
	}
	if claim.asked.Load() != 1 {
		t.Fatal("the turn after the copy recovered did not claim the duty")
	}
}

// lockedWriter serialises writes to w, which the tick and its renewals share.
type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// A PASS STOPS WHEN A COPY IT DECIDES FROM GOES OUT OF SERVICE under it (a pass
// runs for minutes): the renewal asks the verdict first and cuts the pass off
// without renewing, and the turn gives the lease back only once the pass has
// returned, never from the renewal, or a step on its way would land after
// another node took the duty. The kept duty's cases certify the renewal; this
// holds the turn's wiring to it.
//
// Mutation: build the duty's renewal without its decline, and the pass runs on.
func TestAPassStopsWhenACopyItDecidesFromGoesOutOfService(t *testing.T) {
	t.Parallel()
	// A REPOSITORY PAST ITS RETENTION, whose purge is the pass under way.
	e := newSandboxNode(t, parseCompany(t, retainedFor(1, webRepo(""))))
	servesCodeReads(t, e)
	reconciled(t, e)
	removed := activateRevision(t, e, retainedFor(1, ""))
	tickApplies(t, e, fleetReconciler(t, e), removed)
	duty := newPurgeProbe(e).duty

	clock := newFakeDutyClock()
	duty.renewal.clock = clock
	var wrong atomic.Bool
	duty.copies = func(_ context.Context, domains ...string) (string, bool) {
		if wrong.Load() && slices.Contains(domains, codeName) {
			return codeName, true
		}
		return "", false
	}
	claim := newScriptedClaim(answer{held: true})
	duty.claim = claim.claim
	var stepEnded atomic.Bool
	var gaveBack atomic.Int64
	duty.giveBack = func(context.Context) (bool, error) {
		if !stepEnded.Load() {
			t.Error("the duty was given back while the pass's step was still running")
		}
		gaveBack.Add(1)
		return true, nil
	}
	called, cut := make(chan struct{}, 1), make(chan error, 1)
	duty.pass.OnPurged = func(ctx context.Context, _ string) error {
		select {
		case called <- struct{}{}:
		default:
		}
		<-ctx.Done()
		stepEnded.Store(true)
		select {
		case cut <- context.Cause(ctx):
		default:
		}
		return context.Cause(ctx)
	}

	done := make(chan struct{})
	go func() { defer close(done); duty.turn(t.Context()) }()
	if a := claim.await(t); !a.held {
		t.Fatalf("the turn's claim answered %+v, want held", a)
	}
	select {
	case <-called:
	case <-done:
		t.Fatal("the turn returned before its pass handed the purged name on")
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Fatal("the pass never handed the purged name on")
	}
	wrong.Store(true)
	clock.tick(t, duty.renewal.every())
	select {
	case why := <-cut:
		if !errors.Is(why, errDutyDeclined) {
			t.Fatalf("the pass was cut off by %v, want %v", why, errDutyDeclined)
		}
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("a copy the duty decides from went out of service, and the pass ran on")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("the turn never returned")
	}
	if n := claim.count(); n != 1 {
		t.Fatalf("the duty was asked for %d times, want the turn's claim alone: a renewal "+
			"over a copy out of service renews nothing", n)
	}
	if n := gaveBack.Load(); n != 1 {
		t.Fatalf("the turn cut off for a copy out of service gave the duty back %d time(s), "+
			"want once — left to lapse, the lease keeps it from every node for its TTL", n)
	}
}
