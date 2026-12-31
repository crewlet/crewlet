package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
)

// sealingNode is an Engine holding what every node [New] builds holds for the
// integration loop: a fleet store, and the keyring the loop's sink seals
// under.
func sealingNode(t *testing.T) *Engine {
	t.Helper()
	_, cipher := testKeyring(t)
	return &Engine{backends: &Backends{Fleet: coordmem.NewFleet()}, cipher: cipher}
}

// countingPass records whether the loop actually ran it.
type countingPass struct {
	kind integration.Kind
	runs int
}

func (p *countingPass) Kind() integration.Kind { return p.kind }

func (p *countingPass) Run(context.Context, setup.PassInput) ([]integration.Finding, error) {
	p.runs++
	return nil, nil
}

// A NODE WITH NO ACTIVE REVISION CONVERGES NOTHING: it answers the sentinel
// the loop forgets a row on (the ordinary boot posture, not a fault), and the
// pass never runs, having no document to converge.
func TestTheLoopConvergesNothingWithoutACompany(t *testing.T) {
	t.Parallel()
	pass := &countingPass{kind: "desk"}
	c := &passConverger{pass: pass, engine: &Engine{}}

	findings, err := c.Reconcile(t.Context())

	if !errors.Is(err, integration.ErrNotConfigured) {
		t.Errorf("Reconcile = %v, want %v", err, integration.ErrNotConfigured)
	}
	if findings != nil {
		t.Errorf("findings = %v, want none", findings)
	}
	if pass.runs != 0 {
		t.Errorf("the pass ran %d times with no company to converge", pass.runs)
	}
}

// A PASS THAT CANNOT BE HANDED A SEALING SINK DOES NOT RUN, AND IS A FAULT:
// every node holds the keyring, so an unbuildable sink is an engine wired
// without its secret store, recorded and retried, never a state to converge
// in with nothing sealed.
func TestAPassWithNoSinkToSealIntoIsAFault(t *testing.T) {
	t.Parallel()
	pass := &countingPass{kind: "desk"}
	e := &Engine{}
	e.epoch.current.Store(&Company{})
	c := &passConverger{pass: pass, engine: e}

	findings, err := c.Reconcile(t.Context())

	if err == nil || errors.Is(err, integration.ErrNotConfigured) {
		t.Fatalf("Reconcile = (%v, %v), want the fault an unbuildable sink is",
			findings, err)
	}
	if pass.runs != 0 {
		t.Errorf("the pass ran %d times with nowhere to seal what it mints", pass.runs)
	}
}

// capturingPass records what the loop handed it.
type capturingPass struct {
	kind integration.Kind
	in   setup.PassInput
}

func (p *capturingPass) Kind() integration.Kind { return p.kind }

func (p *capturingPass) Run(_ context.Context, in setup.PassInput) ([]integration.Finding, error) {
	p.in = in
	return nil, nil
}

// THE LOOP HANDS A PASS THE VENDORS' ADDRESS AND THE KEY IT IS READ FROM, so
// a pass with no address reports `ingress_blocked` naming the right setting:
// behind a public listener `api.public.external_url`, not `api.external_url`,
// which only the engine knows.
func TestTheLoopHandsAPassTheVendorsAddressAndItsKey(t *testing.T) {
	t.Parallel()
	pass := &capturingPass{kind: "desk"}
	e := sealingNode(t)
	e.epoch.current.Store(&Company{Config: &config.Company{}})
	e.webhookBase, e.webhookBaseKey = "https://hooks.example.com", "api.public.external_url"
	c := &passConverger{pass: pass, engine: e}

	if _, err := c.Reconcile(t.Context()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if pass.in.WebhookBase != e.webhookBase {
		t.Errorf("the pass was handed the address %q, want %q", pass.in.WebhookBase, e.webhookBase)
	}
	if pass.in.WebhookBaseKey != e.webhookBaseKey {
		t.Errorf("the pass was handed the key %q, want %q", pass.in.WebhookBaseKey, e.webhookBaseKey)
	}
}

// hookPass makes its webhook where it may write, and says what is missing where it may not.
type hookPass struct{ made bool }

func (p *hookPass) Kind() integration.Kind { return "desk" }

func (p *hookPass) Run(_ context.Context, in setup.PassInput) ([]integration.Finding, error) {
	p.made = p.made || in.Sink != nil
	if p.made {
		return nil, nil
	}
	return []integration.Finding{{Kind: integration.FindingIngressBlocked,
		Detail: "no webhook yet. Crewlet makes it by itself, within minutes"}}, nil
}

// WHAT THE LOOP DID STANDS ON TOP OF THE LOOK BEFORE IT. The look after a save only
// looks, so it says what is still to be made; the loop's pass right behind it makes
// that, and the list of passes ends with one that has nothing left to do.
//
// Mutation: run the loop's pass past the runner.
func TestTheLoopsPassStandsAfterTheLookThatASaveMade(t *testing.T) {
	t.Parallel()
	e, pass := sealingNode(t), &hookPass{}
	e.epoch.current.Store(&Company{Config: &config.Company{}})
	runner := setup.NewRunner([]setup.Pass{pass}, nil, nil)
	e.setupRunner = func() *setup.Runner { return runner }

	if _, err := runner.Execute(t.Context(), "desk", setup.PassInput{Cause: setup.CauseSave}, "look"); err != nil {
		t.Fatal(err)
	}
	if _, err := (&passConverger{pass: pass, engine: e}).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	runs := runner.Recent("desk")
	if len(runs) != 2 || runs[0].Cause != setup.CauseLoop || len(runs[0].Findings) != 0 ||
		runs[0].Report == nil || runs[0].Report.Phase != integration.PhaseReady {
		t.Fatalf("the newest pass is not the loop's, with nothing left to do: %+v", runs)
	}
	if runs[1].ID != "look" || len(runs[1].Findings) != 1 {
		t.Errorf("the look is not under it: %+v", runs[1])
	}
}

// AND THE KIND IT REPORTS IS THE PASS'S OWN, which is what keys every status
// row the loop writes.
func TestTheConvergerReportsThePassesKind(t *testing.T) {
	t.Parallel()
	c := &passConverger{pass: &countingPass{kind: "desk"}, engine: &Engine{}}
	if got := c.Kind(); got != "desk" {
		t.Errorf("Kind() = %q, want %q", got, "desk")
	}
}

// A PASS THAT A PERSON RAN IS LOOKED AFTER AS THE COMPANY SAYS: on its own interval, and at a
// grant's lapse where that is sooner, as after one of the loop's.
//
// Mutations: take the default interval, and a company that asks to be read each minute or each
// hour waits ten; leave the lapse out, and a grant is held until the interval is over.
func TestTheNextLookAfterAPassByHandIsTheCompanys(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	e := sealingNode(t)
	e.clock, e.fleetTime = fixedClock(now), newFleetClock()
	company := &config.Company{Integrations: config.Integrations{CheckIntervalSeconds: 3600}}
	e.epoch.current.Store(&Company{Config: company})
	settled, _ := integration.Observe(integration.State{}, "desk", nil, nil, now)
	if got := e.NextLook(settled, now); !got.Equal(now.Add(time.Hour)) {
		t.Errorf("a converged app is looked at again at %s, want the company's hour from %s", got, now)
	}
	away, _ := integration.Observe(integration.State{}, "desk", nil, errors.New("no answer"), now)
	if got := e.NextLook(away, now); !got.Equal(now.Add(integration.DefaultSchedule.WaitingBase)) {
		t.Errorf("an app that is away is looked at again at %s, want its first wait from %s", got, now)
	}

	on := true
	company.Roles = []config.Role{{Name: "SRE", Handle: "sre", Integrations: config.RoleIntegrations{
		Connections: map[string]config.RoleConnection{"desk": {Enabled: &on, Grants: []config.SeatGrant{{
			ID: "g0000000001", Permission: "tickets", ExpiresAt: config.SeatGrantLapseIn(fleettime.New(fixedClock(now), nil), 20*time.Minute),
		}}}}}}}
	left, ok := seataccess.NextExpiry(company, "desk", e.FleetTime())
	if !ok || left <= 0 || left > 20*time.Minute {
		t.Fatalf("the premise: the grant lapses in %s (%v)", left, ok)
	}
	if got := e.NextLook(settled, now); !got.Equal(now.Add(left)) {
		t.Errorf("a grant that lapses in %s has it looked at again at %s, from %s", left, got, now)
	}
}

// EVERY SURFACE OF THE BUILD HAS A PASS, on a node with no coordination store as on
// any other: the loop knows a surface by its pass, so a disconnect asked for one
// without would never be carried out.
func TestEverySurfaceHasAPass(t *testing.T) {
	t.Parallel()
	passes := (&Engine{}).setupPasses()
	for _, kind := range integration.Kinds {
		if !slices.ContainsFunc(passes, func(p setup.Pass) bool { return p.Kind() == kind }) {
			t.Errorf("no pass converges %s", kind)
		}
	}
}
