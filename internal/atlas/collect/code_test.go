package collect_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/integration"
)

// fakeHost is a source that also hosts repositories.
type fakeHost struct{ fakeSource }

func (*fakeHost) Kind() integration.Kind { return integration.KindGitHub }

func (*fakeHost) OpenCode(context.Context, collect.Input) (collect.CodeSession, error) {
	return nil, nil
}

// fakePass is a code pass that says when it is due and records what the duty
// asked of it, and which of these forges it was told to keep.
type fakePass struct {
	due      bool
	asked    []string
	forges   []integration.Kind
	retained []integration.Kind
}

func (p *fakePass) Due(_ context.Context, kind integration.Kind, _ time.Duration, _ time.Time) bool {
	return p.due
}

func (p *fakePass) Pass(ctx context.Context, host collect.CodeHost, in collect.Input, now time.Time) {
	_, bounded := ctx.Deadline()
	if in.Config == nil || !in.Now.Equal(now) || !bounded {
		p.asked = append(p.asked, "a pass without the document, the read's instant or a deadline")
		return
	}
	p.asked = append(p.asked, "pass "+host.Kind().String())
}

func (p *fakePass) Retain(ctx context.Context, hosts func(integration.Kind) bool) {
	p.retained = nil
	for _, kind := range p.forges {
		if _, bounded := ctx.Deadline(); bounded && hosts(kind) {
			p.retained = append(p.retained, kind)
		}
	}
}

// A FORGE'S REPOSITORIES ARE READ AS A VISIT OF THEIR OWN: the duty asks the
// pass about every connected source that hosts code, after the source's own
// read and whether or not that read was due; it runs the pass only while it
// holds the duty, which it claims again for it; and a source that hosts none is
// never asked.
//
// Mutation: run the pass only when the source's own read is due, and a pass
// that left work behind waits out the hour instead of five minutes.
func TestAForgesRepositoriesAreReadAsAVisitOfTheirOwn(t *testing.T) {
	t.Parallel()
	store, err := collect.NewCoordStore(memory.NewFleet())
	if err != nil {
		t.Fatal(err)
	}
	company := &config.Company{Name: "acme"}
	company.Integrations.GitHub = &config.GitHub{Enabled: true, Provisioning: &config.GitHubProvisioning{Org: "acme"}}
	company.Integrations.Scaleway = &config.Scaleway{Enabled: true, Provisioning: &config.ScalewayProvisioning{
		OrganizationID: "11111111-1111-4111-8111-111111111111", SecretKey: "${SCW_KEY}"}}
	host, plain, pass := &fakeHost{}, &fakeSource{}, &fakePass{due: true}
	clock, held, claims := t0, true, 0
	worker, err := collect.New(collect.Options{
		Sources:  []collect.Source{plain, host},
		Store:    store,
		Log:      newFakeLog(),
		Input:    func(context.Context) (collect.Input, bool) { return collect.Input{Config: company}, true },
		Interval: func() time.Duration { return time.Hour },
		ClaimDuty: func(context.Context) (bool, error) {
			claims++
			return held, nil
		},
		Code: pass,
		Now:  func() time.Time { return clock },
	})
	if err != nil {
		t.Fatal(err)
	}
	tick := func(after time.Duration) {
		clock = clock.Add(after)
		worker.Tick(t.Context())
	}
	// Both sources are due and read; the forge's pass follows its read.
	tick(0)
	if !slices.Equal(pass.asked, []string{"pass github"}) || host.reads != 1 || plain.reads != 1 || claims != 4 {
		t.Fatalf("the first tick asked %v after %d and %d reads and %d claims", pass.asked, host.reads, plain.reads, claims)
	}
	// Five minutes on, no source is due and the pass is: it runs alone.
	tick(5 * time.Minute)
	if len(pass.asked) != 2 || host.reads != 1 {
		t.Fatalf("a pass due between the source's reads: %v after %d reads", pass.asked, host.reads)
	}
	// A pass that is not due is not run, and one this node may not run is not.
	pass.due = false
	tick(time.Minute)
	pass.due, held = true, false
	tick(time.Minute)
	if len(pass.asked) != 2 {
		t.Fatalf("a pass ran that was not due or not this node's: %v", pass.asked)
	}
}

// hostingApp is a connection's source: on where its module has something for the atlas.
type hostingApp struct {
	fakeSource
	name string
	on   bool
}

func (a *hostingApp) Kind() integration.Kind { return integration.Kind(a.name) }

func (a *hostingApp) On(*config.Company) bool { return a.on }

// hostingCode is one whose module hosts code too.
type hostingCode struct{ hostingApp }

func (*hostingCode) OpenCode(context.Context, collect.Input) (collect.CodeSession, error) {
	return nil, nil
}

// WHAT A FORGE'S FILES DECLARED IS KEPT AS LONG AS THE COMPANY HAS THE FORGE. One it
// disconnected is told apart from one that has no source just now: a connection's module
// that could not be read says nothing of the connection. One whose module hosts no code
// any more is gone.
//
// Mutation: keep the forges with a source alone, and a module this node could not read for
// a minute withdraws all that its repositories say, which are then read again.
func TestAForgeIsKeptAsLongAsTheCompanyHasIt(t *testing.T) {
	t.Parallel()
	store, err := collect.NewCoordStore(memory.NewFleet())
	if err != nil {
		t.Fatal(err)
	}
	company := &config.Company{Name: "acme"}
	company.Integrations.GitHub = &config.GitHub{Enabled: true, Provisioning: &config.GitHubProvisioning{Org: "acme"}}
	company.Integrations.Connections = map[string]config.Connection{"forge": {}, "desk": {}, "unread": {}}
	pass := &fakePass{forges: []integration.Kind{"desk", "forge", "github", "gitlab", "gone", "unread"}}
	worker, err := collect.New(collect.Options{
		Sources: []collect.Source{&fakeHost{}},
		More: func() []collect.Source {
			return []collect.Source{&hostingCode{hostingApp{name: "forge", on: true}}, &hostingApp{name: "desk", on: true}}
		},
		Store: store, Log: newFakeLog(), Code: pass,
		Input:     func(context.Context) (collect.Input, bool) { return collect.Input{Config: company}, true },
		Interval:  func() time.Duration { return time.Hour },
		ClaimDuty: func(context.Context) (bool, error) { return true, nil },
		Now:       func() time.Time { return t0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	worker.Tick(t.Context())
	if want := []integration.Kind{"forge", "github", "unread"}; !slices.Equal(pass.retained, want) {
		t.Errorf("the forges kept are %v, want %v", pass.retained, want)
	}
	company.Integrations.GitHub = nil
	delete(company.Integrations.Connections, "unread")
	worker.Tick(t.Context())
	if want := []integration.Kind{"forge"}; !slices.Equal(pass.retained, want) {
		t.Errorf("after two were disconnected the forges kept are %v, want %v", pass.retained, want)
	}
}
